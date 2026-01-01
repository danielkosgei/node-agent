// Package main provides the entry point for the node agent daemon.
package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net"
	"os"
	"time"

	"google.golang.org/grpc"

	pb "github.com/narvanalabs/node-agent/api/proto"
	"github.com/narvanalabs/node-agent/internal/api"
	"github.com/narvanalabs/node-agent/internal/config"
	"github.com/narvanalabs/node-agent/internal/controlplane"
	"github.com/narvanalabs/node-agent/internal/deployment"
	"github.com/narvanalabs/node-agent/internal/health"
	"github.com/narvanalabs/node-agent/internal/logs"
	"github.com/narvanalabs/node-agent/internal/nix"
	"github.com/narvanalabs/node-agent/internal/podman"
	"github.com/narvanalabs/node-agent/internal/resources"
	"github.com/narvanalabs/node-agent/internal/router"
	"github.com/narvanalabs/node-agent/internal/shutdown"
	"github.com/narvanalabs/node-agent/internal/state"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("Fatal error: %v", err)
	}
}

func run() error {
	log.Println("Node Agent starting...")

	// Initialize logger
	logger := slog.Default()

	// Load configuration
	loader := config.NewConfigLoader()
	cfg, err := loader.Load()
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	// Validate configuration
	if err := loader.Validate(cfg); err != nil {
		return fmt.Errorf("configuration validation failed: %w", err)
	}

	log.Printf("Configuration loaded: NodeID=%s, GRPCPort=%d, ControlPlane=%s",
		cfg.NodeID, cfg.GRPCPort, cfg.ControlPlaneAddr)

	// Initialize components
	components, err := initializeComponents(cfg, logger)
	if err != nil {
		return fmt.Errorf("failed to initialize components: %w", err)
	}

	// Create shutdown coordinator
	shutdownCoord := shutdown.NewCoordinator(cfg.ShutdownTimeout)

	// Start gRPC server
	grpcServer, listener, err := startGRPCServer(cfg, components)
	if err != nil {
		return fmt.Errorf("failed to start gRPC server: %w", err)
	}

	// Register components for graceful shutdown (in reverse order of startup)
	shutdownCoord.Register(shutdown.NewGRPCServerWrapper("gRPC Server", grpcServer))
	shutdownCoord.Register(shutdown.NewControlPlaneClientWrapper("Control Plane Client", components.cpClient, components.infoProvider))
	shutdownCoord.Register(shutdown.NewHealthCheckerWrapper("Health Checker", components.healthChecker))
	shutdownCoord.Register(shutdown.NewDeploymentManagerWrapper("Deployment Manager", components.deploymentMgr))

	// Start health checker
	ctx := context.Background()
	if err := components.healthChecker.Start(ctx); err != nil {
		return fmt.Errorf("failed to start health checker: %w", err)
	}
	log.Println("Health checker started")

	// Reconcile existing deployments
	if err := components.deploymentMgr.Reconcile(ctx); err != nil {
		log.Printf("Warning: failed to reconcile deployments: %v", err)
	} else {
		log.Println("Deployment reconciliation complete")
	}

	// Get node info for registration
	nodeInfo := components.infoProvider.GetNodeInfo()

	// Start the control plane client (connects, registers, and starts heartbeat/command loops)
	if err := components.cpClient.Start(ctx, nodeInfo); err != nil {
		return fmt.Errorf("failed to start control plane client: %w", err)
	}
	log.Println("Control plane client started")

	// Start serving gRPC requests in background
	go func() {
		log.Printf("gRPC server listening on port %d", cfg.GRPCPort)
		if err := grpcServer.Serve(listener); err != nil {
			log.Printf("gRPC server error: %v", err)
		}
	}()

	log.Println("Node Agent ready")

	// Wait for shutdown signal
	shutdownCoord.WaitForSignal()

	log.Println("Node Agent shutdown complete")
	return nil
}

// agentComponents holds all initialized components.
type agentComponents struct {
	podmanClient  podman.Client
	stateStore    state.StateStore
	healthChecker health.Checker
	nixFetcher    nix.Fetcher
	logStreamer   logs.Streamer
	resourceColl  resources.Collector
	deploymentMgr deployment.Manager
	cpClient      *controlplane.Client
	cmdHandler    *controlplane.DeploymentCommandHandler
	infoProvider  *controlplane.ResourceCollectorAdapter
}

// initializeComponents creates and initializes all agent components.
func initializeComponents(cfg *config.Config, logger *slog.Logger) (*agentComponents, error) {
	// Initialize Podman client
	podmanClient := podman.NewHTTPClient(cfg.PodmanSocket)

	// Verify Podman is available
	ctx := context.Background()
	if err := podmanClient.Ping(ctx); err != nil {
		return nil, fmt.Errorf("podman unavailable: %w", err)
	}

	// Check if running in rootless mode
	rootless, err := podmanClient.IsRootless(ctx)
	if err != nil {
		log.Printf("Warning: could not determine Podman mode: %v", err)
	} else if rootless {
		log.Println("Podman running in rootless mode")
	} else {
		log.Println("Podman running in root mode")
	}

	// Initialize state store
	stateStore, err := state.NewFileStore(cfg.StateDir)
	if err != nil {
		return nil, fmt.Errorf("failed to create state store: %w", err)
	}

	// Initialize health checker
	healthChecker := health.NewChecker()

	// Initialize Nix fetcher (optional - may not be configured)
	var nixFetcher nix.Fetcher
	if cfg.AtticURL != "" {
		nixFetcher, err = nix.NewAtticFetcher(nix.AtticConfig{
			AtticURL:     cfg.AtticURL,
			AtticToken:   cfg.AtticToken,
			NixStorePath: "/nix/store",
		})
		if err != nil {
			log.Printf("Warning: failed to initialize Nix fetcher: %v", err)
		} else {
			log.Printf("Nix fetcher initialized with Attic URL: %s", cfg.AtticURL)
		}
	}

	// Initialize log streamer
	logStreamer := logs.NewStreamer(podmanClient)

	// Initialize resource collector
	resourceColl := resources.NewSystemCollector("/")

	// Initialize Caddy router for service routing
	caddyRouter := router.NewCaddyRouter(router.DefaultConfig(), logger)

	// Initialize deployment manager
	deploymentMgr := deployment.NewManager(
		deployment.ManagerConfig{
			MaxRestarts:              cfg.MaxRestarts,
			StopTimeout:              cfg.ShutdownTimeout,
			MaxConcurrentDeployments: cfg.MaxConcurrentDeployments,
		},
		podmanClient,
		stateStore,
		healthChecker,
		nixFetcher,
		logStreamer,
		caddyRouter,
	)

	// Get node address for registration
	nodeAddr := getNodeAddress()

	// Create command handler for gRPC client
	cmdHandler := controlplane.NewDeploymentCommandHandler(deploymentMgr, logStreamer, logger)

	// Create resource collector adapter for node info
	var nixFetcherAdapter controlplane.NixFetcher
	if nixFetcher != nil {
		nixFetcherAdapter = &nixFetcherWrapper{nixFetcher}
	}

	infoProvider := controlplane.NewResourceCollectorAdapter(
		cfg.NodeID,
		cfg.Hostname,
		nodeAddr,
		cfg.GRPCPort,
		&resourceCollectorWrapper{resourceColl},
		nixFetcherAdapter,
		deploymentMgr,
	)

	// Extract gRPC address from control plane address
	// The control plane address may be in HTTP format, we need to convert it
	grpcAddr := extractGRPCAddress(cfg.ControlPlaneAddr)

	// Create control plane gRPC client configuration
	cpClientCfg := &controlplane.Config{
		ControlPlaneAddr:  grpcAddr,
		AuthToken:         os.Getenv("AGENT_AUTH_TOKEN"),
		HeartbeatInterval: cfg.HeartbeatInterval,
		InitialBackoff:    1 * time.Second,
		MaxBackoff:        60 * time.Second,
		BackoffMultiplier: 2.0,
		BackoffJitter:     0.2,
		KeepaliveTime:     30 * time.Second,
		KeepaliveTimeout:  10 * time.Second,
	}

	// Create control plane client
	cpClient, err := controlplane.NewClient(cpClientCfg, cmdHandler, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to create control plane client: %w", err)
	}

	// Create status reporter and wire it to the deployment manager
	statusReporter := controlplane.NewStatusReporter(cpClient, logger)
	deploymentMgr.SetStatusReporter(statusReporter)

	return &agentComponents{
		podmanClient:  podmanClient,
		stateStore:    stateStore,
		healthChecker: healthChecker,
		nixFetcher:    nixFetcher,
		logStreamer:   logStreamer,
		resourceColl:  resourceColl,
		deploymentMgr: deploymentMgr,
		cpClient:      cpClient,
		cmdHandler:    cmdHandler,
		infoProvider:  infoProvider,
	}, nil
}

// resourceCollectorWrapper wraps the resources.Collector to implement controlplane.ResourceCollector.
type resourceCollectorWrapper struct {
	coll resources.Collector
}

func (w *resourceCollectorWrapper) Collect() (*controlplane.ResourceMetrics, error) {
	metrics, err := w.coll.Collect()
	if err != nil {
		return nil, err
	}
	return &controlplane.ResourceMetrics{
		CPUTotal:        metrics.CPUTotal,
		CPUAvailable:    metrics.CPUAvailable,
		MemoryTotal:     metrics.MemoryTotal,
		MemoryAvailable: metrics.MemoryAvailable,
		DiskTotal:       metrics.DiskTotal,
		DiskAvailable:   metrics.DiskAvailable,
	}, nil
}

// nixFetcherWrapper wraps the nix.Fetcher to implement controlplane.NixFetcher.
type nixFetcherWrapper struct {
	fetcher nix.Fetcher
}

func (w *nixFetcherWrapper) ListCachedPaths() ([]string, error) {
	return w.fetcher.ListCachedPaths()
}

// extractGRPCAddress extracts the gRPC address from a control plane address.
// If the address is in HTTP format (http://host:port), it extracts host:grpcPort.
// Otherwise, it returns the address as-is.
func extractGRPCAddress(addr string) string {
	// Remove http:// or https:// prefix
	addr = trimHTTPPrefix(addr)

	// If the address contains a port, check if it's the HTTP port (8080)
	// and replace with gRPC port (9090)
	if idx := lastIndex(addr, ':'); idx != -1 {
		host := addr[:idx]
		port := addr[idx+1:]
		// If it's the default HTTP port, use the default gRPC port
		if port == "8080" {
			return host + ":9090"
		}
	} else {
		// No port specified, add default gRPC port
		return addr + ":9090"
	}

	return addr
}

func trimHTTPPrefix(addr string) string {
	if len(addr) >= 7 && addr[:7] == "http://" {
		return addr[7:]
	}
	if len(addr) >= 8 && addr[:8] == "https://" {
		return addr[8:]
	}
	return addr
}

func lastIndex(s string, c byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// startGRPCServer creates and starts the gRPC server.
func startGRPCServer(cfg *config.Config, components *agentComponents) (*grpc.Server, net.Listener, error) {
	// Create listener
	addr := fmt.Sprintf(":%d", cfg.GRPCPort)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to listen on %s: %w", addr, err)
	}

	// Create gRPC server
	grpcServer := grpc.NewServer()

	// Create and register agent service
	agentServer := api.NewAgentServer(components.deploymentMgr, components.logStreamer)
	pb.RegisterAgentServiceServer(grpcServer, agentServer)

	return grpcServer, listener, nil
}

// getNodeAddress returns the node's IP address for registration.
func getNodeAddress() string {
	// Try to get the address from environment variable first
	if addr := os.Getenv("AGENT_ADDRESS"); addr != "" {
		return addr
	}

	// Try to get the hostname
	hostname, err := os.Hostname()
	if err == nil && hostname != "" {
		return hostname
	}

	// Fall back to localhost
	return "localhost"
}
