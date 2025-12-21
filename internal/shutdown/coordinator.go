// Package shutdown provides graceful shutdown coordination for the node agent.
package shutdown

import (
	"context"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// Coordinator manages graceful shutdown of the node agent.
// It handles SIGTERM signals, stops accepting new requests,
// waits for in-progress operations, and leaves containers running.
type Coordinator struct {
	timeout time.Duration

	// shutdownCh is closed when shutdown is initiated
	shutdownCh chan struct{}
	// doneCh is closed when shutdown is complete
	doneCh chan struct{}

	// components to shut down
	components []ShutdownComponent

	mu           sync.RWMutex
	shuttingDown bool
	forceExit    bool
}

// ShutdownComponent represents a component that can be gracefully shut down.
type ShutdownComponent interface {
	// Name returns the component name for logging.
	Name() string
	// Shutdown gracefully shuts down the component.
	// The context will be cancelled if the shutdown timeout is exceeded.
	Shutdown(ctx context.Context) error
}

// NewCoordinator creates a new shutdown coordinator.
func NewCoordinator(timeout time.Duration) *Coordinator {
	return &Coordinator{
		timeout:    timeout,
		shutdownCh: make(chan struct{}),
		doneCh:     make(chan struct{}),
		components: make([]ShutdownComponent, 0),
	}
}

// Register adds a component to be shut down during graceful shutdown.
// Components are shut down in the order they are registered.
func (c *Coordinator) Register(component ShutdownComponent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.components = append(c.components, component)
}


// IsShuttingDown returns true if shutdown has been initiated.
func (c *Coordinator) IsShuttingDown() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.shuttingDown
}

// WasForceExit returns true if the shutdown was forced due to timeout.
func (c *Coordinator) WasForceExit() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.forceExit
}

// ShutdownCh returns a channel that is closed when shutdown is initiated.
// This can be used by components to detect shutdown.
func (c *Coordinator) ShutdownCh() <-chan struct{} {
	return c.shutdownCh
}

// Done returns a channel that is closed when shutdown is complete.
func (c *Coordinator) Done() <-chan struct{} {
	return c.doneCh
}

// WaitForSignal blocks until a SIGTERM or SIGINT signal is received,
// then initiates graceful shutdown.
func (c *Coordinator) WaitForSignal() {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	sig := <-sigCh
	log.Printf("Received signal %v, initiating graceful shutdown", sig)

	c.Shutdown()
}

// Shutdown initiates graceful shutdown.
// It stops accepting new requests, waits for in-progress operations,
// and leaves containers running for recovery after restart.
func (c *Coordinator) Shutdown() {
	c.mu.Lock()
	if c.shuttingDown {
		c.mu.Unlock()
		return
	}
	c.shuttingDown = true
	close(c.shutdownCh)
	c.mu.Unlock()

	// Create a context with timeout
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	// Shut down all components
	c.shutdownComponents(ctx)

	// Check if we timed out
	if ctx.Err() == context.DeadlineExceeded {
		c.mu.Lock()
		c.forceExit = true
		c.mu.Unlock()
		log.Printf("WARNING: Shutdown timeout exceeded (%v), forcing exit", c.timeout)
	}

	close(c.doneCh)
}


// shutdownComponents shuts down all registered components in order.
func (c *Coordinator) shutdownComponents(ctx context.Context) {
	c.mu.RLock()
	components := make([]ShutdownComponent, len(c.components))
	copy(components, c.components)
	c.mu.RUnlock()

	for _, component := range components {
		select {
		case <-ctx.Done():
			log.Printf("Shutdown timeout reached, skipping remaining components")
			return
		default:
		}

		log.Printf("Shutting down %s...", component.Name())
		if err := component.Shutdown(ctx); err != nil {
			log.Printf("Error shutting down %s: %v", component.Name(), err)
		} else {
			log.Printf("Successfully shut down %s", component.Name())
		}
	}
}

// GRPCServerWrapper wraps a gRPC server for graceful shutdown.
type GRPCServerWrapper struct {
	name   string
	server GRPCServer
}

// GRPCServer is the interface for a gRPC server that can be gracefully stopped.
type GRPCServer interface {
	GracefulStop()
}

// NewGRPCServerWrapper creates a new GRPCServerWrapper.
func NewGRPCServerWrapper(name string, server GRPCServer) *GRPCServerWrapper {
	return &GRPCServerWrapper{
		name:   name,
		server: server,
	}
}

// Name returns the component name.
func (w *GRPCServerWrapper) Name() string {
	return w.name
}

// Shutdown gracefully stops the gRPC server.
func (w *GRPCServerWrapper) Shutdown(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		w.server.GracefulStop()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}


// DeploymentManagerWrapper wraps a deployment manager for graceful shutdown.
type DeploymentManagerWrapper struct {
	name    string
	manager DeploymentManager
}

// DeploymentManager is the interface for a deployment manager that can be shut down.
type DeploymentManager interface {
	Shutdown(ctx context.Context) error
}

// NewDeploymentManagerWrapper creates a new DeploymentManagerWrapper.
func NewDeploymentManagerWrapper(name string, manager DeploymentManager) *DeploymentManagerWrapper {
	return &DeploymentManagerWrapper{
		name:    name,
		manager: manager,
	}
}

// Name returns the component name.
func (w *DeploymentManagerWrapper) Name() string {
	return w.name
}

// Shutdown gracefully shuts down the deployment manager.
func (w *DeploymentManagerWrapper) Shutdown(ctx context.Context) error {
	return w.manager.Shutdown(ctx)
}

// HeartbeatManagerWrapper wraps a heartbeat manager for graceful shutdown.
type HeartbeatManagerWrapper struct {
	name    string
	manager HeartbeatManager
}

// HeartbeatManager is the interface for a heartbeat manager that can be stopped.
type HeartbeatManager interface {
	Stop() error
}

// NewHeartbeatManagerWrapper creates a new HeartbeatManagerWrapper.
func NewHeartbeatManagerWrapper(name string, manager HeartbeatManager) *HeartbeatManagerWrapper {
	return &HeartbeatManagerWrapper{
		name:    name,
		manager: manager,
	}
}

// Name returns the component name.
func (w *HeartbeatManagerWrapper) Name() string {
	return w.name
}

// Shutdown stops the heartbeat manager.
func (w *HeartbeatManagerWrapper) Shutdown(ctx context.Context) error {
	return w.manager.Stop()
}


// HealthCheckerWrapper wraps a health checker for graceful shutdown.
type HealthCheckerWrapper struct {
	name    string
	checker HealthChecker
}

// HealthChecker is the interface for a health checker that can be stopped.
type HealthChecker interface {
	Stop() error
}

// NewHealthCheckerWrapper creates a new HealthCheckerWrapper.
func NewHealthCheckerWrapper(name string, checker HealthChecker) *HealthCheckerWrapper {
	return &HealthCheckerWrapper{
		name:    name,
		checker: checker,
	}
}

// Name returns the component name.
func (w *HealthCheckerWrapper) Name() string {
	return w.name
}

// Shutdown stops the health checker.
func (w *HealthCheckerWrapper) Shutdown(ctx context.Context) error {
	return w.checker.Stop()
}

// FuncWrapper wraps a shutdown function as a ShutdownComponent.
type FuncWrapper struct {
	name string
	fn   func(ctx context.Context) error
}

// NewFuncWrapper creates a new FuncWrapper.
func NewFuncWrapper(name string, fn func(ctx context.Context) error) *FuncWrapper {
	return &FuncWrapper{
		name: name,
		fn:   fn,
	}
}

// Name returns the component name.
func (w *FuncWrapper) Name() string {
	return w.name
}

// Shutdown calls the wrapped function.
func (w *FuncWrapper) Shutdown(ctx context.Context) error {
	return w.fn(ctx)
}

// ControlPlaneClientWrapper wraps a control plane client for graceful shutdown.
type ControlPlaneClientWrapper struct {
	name     string
	client   ControlPlaneClient
	nodeInfo NodeInfoProvider
}

// ControlPlaneClient is the interface for a control plane client that can be gracefully shut down.
type ControlPlaneClient interface {
	GracefulShutdownInterface(ctx context.Context, info interface{}) error
}

// NodeInfoProvider provides node information for the draining heartbeat.
type NodeInfoProvider interface {
	GetNodeInfoInterface() interface{}
}

// NewControlPlaneClientWrapper creates a new ControlPlaneClientWrapper.
func NewControlPlaneClientWrapper(name string, client ControlPlaneClient, nodeInfo NodeInfoProvider) *ControlPlaneClientWrapper {
	return &ControlPlaneClientWrapper{
		name:     name,
		client:   client,
		nodeInfo: nodeInfo,
	}
}

// Name returns the component name.
func (w *ControlPlaneClientWrapper) Name() string {
	return w.name
}

// Shutdown gracefully shuts down the control plane client.
func (w *ControlPlaneClientWrapper) Shutdown(ctx context.Context) error {
	var info interface{}
	if w.nodeInfo != nil {
		info = w.nodeInfo.GetNodeInfoInterface()
	}
	return w.client.GracefulShutdownInterface(ctx, info)
}
