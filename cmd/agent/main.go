// Package main provides the entry point for the node agent daemon.
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"

	"google.golang.org/grpc"

	pb "github.com/narvanalabs/node-agent/api/proto"
	"github.com/narvanalabs/node-agent/internal/api"
	"github.com/narvanalabs/node-agent/internal/config"
	"github.com/narvanalabs/node-agent/internal/deployment"
	"github.com/narvanalabs/node-agent/internal/health"
	"github.com/narvanalabs/node-agent/internal/heartbeat"
	"github.com/narvanalabs/node-agent/internal/logs"
	"github.com/narvanalabs/node-agent/internal/nix"
	"github.com/narvanalabs/node-agent/internal/podman"
	"github.com/narvanalabs/node-agent/internal/resources"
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
	components, err := initializeComponents(cfg)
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
	shutdownCoord.Register(shutdown.NewHeartbeatManagerWrapper("Heartbeat Manager", components.heartbeatMgr))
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

	// Start heartbeat manager
	if err := components.heartbeatMgr.Start(ctx); err != nil {
		return fmt.Errorf("failed to start heartbeat manager: %w", err)
	}
	log.Println("Heartbeat manager started")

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
	heartbeatMgr  heartbeat.Manager
}

// initializeComponents creates and initializes all agent components.
func initializeComponents(cfg *config.Config) (*agentComponents, error) {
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
	)

	// Get node address for heartbeat
	nodeAddr := getNodeAddress()

	// Initialize heartbeat manager with capacity provider (Requirement 14.5)
	heartbeatMgr := heartbeat.NewHeartbeatManagerWithCapacity(
		&heartbeat.Config{
			NodeID:            cfg.NodeID,
			Hostname:          cfg.Hostname,
			Address:           nodeAddr,
			GRPCPort:          cfg.GRPCPort,
			ControlPlaneAddr:  cfg.ControlPlaneAddr,
			HeartbeatInterval: cfg.HeartbeatInterval,
		},
		resourceColl,
		nixFetcher,
		deploymentMgr,
	)

	return &agentComponents{
		podmanClient:  podmanClient,
		stateStore:    stateStore,
		healthChecker: healthChecker,
		nixFetcher:    nixFetcher,
		logStreamer:   logStreamer,
		resourceColl:  resourceColl,
		deploymentMgr: deploymentMgr,
		heartbeatMgr:  heartbeatMgr,
	}, nil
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
