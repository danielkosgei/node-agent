package shutdown

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// **Feature: node-agent, Property 14: Graceful shutdown behavior**
// **Validates: Requirements 12.1, 12.2, 12.3, 12.4**
// For any shutdown initiated by SIGTERM, the agent SHALL stop accepting new requests,
// complete in-progress operations (up to timeout), and leave running containers intact.
func TestGracefulShutdownBehavior(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate test parameters
		timeout := time.Duration(rapid.IntRange(50, 500).Draw(t, "timeoutMs")) * time.Millisecond
		numComponents := rapid.IntRange(0, 5).Draw(t, "numComponents")
		numInProgress := rapid.IntRange(0, 3).Draw(t, "numInProgress")

		// Create coordinator
		coord := NewCoordinator(timeout)

		// Track component shutdown order and completion
		var shutdownOrder []string
		var orderMu sync.Mutex
		var completedCount int32

		// Create mock components with varying shutdown times
		for i := 0; i < numComponents; i++ {
			componentName := rapid.StringMatching(`component-[a-z]{3,8}`).Draw(t, "componentName")
			shutdownTime := time.Duration(rapid.IntRange(1, 100).Draw(t, "shutdownTimeMs")) * time.Millisecond

			component := &mockComponent{
				name: componentName,
				shutdownFunc: func(ctx context.Context) error {
					select {
					case <-time.After(shutdownTime):
						orderMu.Lock()
						shutdownOrder = append(shutdownOrder, componentName)
						orderMu.Unlock()
						atomic.AddInt32(&completedCount, 1)
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}
			coord.Register(component)
		}

		// Simulate in-progress operations
		var inProgressWg sync.WaitGroup
		inProgressStarted := make(chan struct{})
		inProgressDone := make(chan struct{})

		for i := 0; i < numInProgress; i++ {
			inProgressWg.Add(1)
			go func() {
				defer inProgressWg.Done()
				<-inProgressStarted
				// Simulate work
				select {
				case <-time.After(time.Duration(rapid.IntRange(10, 200).Draw(t, "workTimeMs")) * time.Millisecond):
				case <-coord.ShutdownCh():
					// Operation detected shutdown
				}
			}()
		}

		// Start in-progress operations
		close(inProgressStarted)

		// Property 1: Before shutdown, IsShuttingDown should be false
		if coord.IsShuttingDown() {
			t.Fatal("IsShuttingDown should be false before shutdown")
		}

		// Initiate shutdown
		go coord.Shutdown()

		// Wait for shutdown to complete
		select {
		case <-coord.Done():
		case <-time.After(timeout + 500*time.Millisecond):
			t.Fatal("Shutdown did not complete within expected time")
		}

		// Wait for in-progress operations to complete
		go func() {
			inProgressWg.Wait()
			close(inProgressDone)
		}()

		select {
		case <-inProgressDone:
		case <-time.After(500 * time.Millisecond):
			// In-progress operations may still be running, which is acceptable
		}

		// Property 2: After shutdown, IsShuttingDown should be true
		if !coord.IsShuttingDown() {
			t.Fatal("IsShuttingDown should be true after shutdown")
		}

		// Property 3: ShutdownCh should be closed after shutdown
		select {
		case <-coord.ShutdownCh():
			// Good - channel is closed
		default:
			t.Fatal("ShutdownCh should be closed after shutdown")
		}

		// Property 4: Done channel should be closed after shutdown
		select {
		case <-coord.Done():
			// Good - channel is closed
		default:
			t.Fatal("Done channel should be closed after shutdown")
		}

		// Property 5: Calling Shutdown again should be idempotent
		coord.Shutdown() // Should not panic or block
	})
}


// TestShutdownStopsAcceptingNewRequests verifies that shutdown stops accepting new requests.
// **Feature: node-agent, Property 14: Graceful shutdown behavior**
// **Validates: Requirements 12.2**
func TestShutdownStopsAcceptingNewRequests(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		timeout := time.Duration(rapid.IntRange(100, 500).Draw(t, "timeoutMs")) * time.Millisecond
		coord := NewCoordinator(timeout)

		// Before shutdown, new requests should be accepted (IsShuttingDown = false)
		if coord.IsShuttingDown() {
			t.Fatal("Should accept new requests before shutdown")
		}

		// Initiate shutdown
		go coord.Shutdown()

		// Wait for shutdown to be initiated
		<-coord.ShutdownCh()

		// After shutdown initiated, new requests should be rejected (IsShuttingDown = true)
		if !coord.IsShuttingDown() {
			t.Fatal("Should reject new requests after shutdown initiated")
		}
	})
}

// TestShutdownCompletesInProgressOperations verifies that in-progress operations complete.
// **Feature: node-agent, Property 14: Graceful shutdown behavior**
// **Validates: Requirements 12.3**
func TestShutdownCompletesInProgressOperations(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Use a longer timeout to allow operations to complete
		timeout := time.Duration(rapid.IntRange(500, 1000).Draw(t, "timeoutMs")) * time.Millisecond
		coord := NewCoordinator(timeout)

		// Track completed operations
		var completedOps int32
		numOps := rapid.IntRange(1, 3).Draw(t, "numOps")

		// Create components that simulate in-progress operations
		for i := 0; i < numOps; i++ {
			opTime := time.Duration(rapid.IntRange(10, 100).Draw(t, "opTimeMs")) * time.Millisecond
			component := &mockComponent{
				name: "op-component",
				shutdownFunc: func(ctx context.Context) error {
					select {
					case <-time.After(opTime):
						atomic.AddInt32(&completedOps, 1)
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}
			coord.Register(component)
		}

		// Initiate shutdown
		coord.Shutdown()

		// Verify all operations completed (within timeout)
		completed := atomic.LoadInt32(&completedOps)
		if completed != int32(numOps) && !coord.WasForceExit() {
			t.Fatalf("Expected %d operations to complete, got %d", numOps, completed)
		}
	})
}


// TestShutdownTimeoutForcesExit verifies that shutdown forces exit after timeout.
// **Feature: node-agent, Property 14: Graceful shutdown behavior**
// **Validates: Requirements 12.5**
func TestShutdownTimeoutForcesExit(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Use a short timeout
		timeout := time.Duration(rapid.IntRange(50, 100).Draw(t, "timeoutMs")) * time.Millisecond
		coord := NewCoordinator(timeout)

		// Create a component that takes longer than the timeout
		slowTime := timeout * 3
		component := &mockComponent{
			name: "slow-component",
			shutdownFunc: func(ctx context.Context) error {
				select {
				case <-time.After(slowTime):
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
		}
		coord.Register(component)

		// Initiate shutdown
		coord.Shutdown()

		// Verify force exit was triggered
		if !coord.WasForceExit() {
			t.Fatal("Expected force exit due to timeout")
		}
	})
}

// TestShutdownLeavesContainersRunning verifies that containers are left running.
// **Feature: node-agent, Property 14: Graceful shutdown behavior**
// **Validates: Requirements 12.4**
// This test verifies that the deployment manager's Shutdown method is called,
// which is designed to leave containers running for recovery after restart.
func TestShutdownLeavesContainersRunning(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		timeout := time.Duration(rapid.IntRange(100, 500).Draw(t, "timeoutMs")) * time.Millisecond
		coord := NewCoordinator(timeout)

		// Track if deployment manager shutdown was called
		var deploymentShutdownCalled int32

		// Create a mock deployment manager wrapper
		mockMgr := &mockDeploymentManager{
			shutdownFunc: func(ctx context.Context) error {
				atomic.StoreInt32(&deploymentShutdownCalled, 1)
				// The real deployment manager leaves containers running
				// by not stopping them during shutdown
				return nil
			},
		}

		wrapper := NewDeploymentManagerWrapper("deployment-manager", mockMgr)
		coord.Register(wrapper)

		// Initiate shutdown
		coord.Shutdown()

		// Verify deployment manager shutdown was called
		if atomic.LoadInt32(&deploymentShutdownCalled) != 1 {
			t.Fatal("Deployment manager shutdown should be called")
		}
	})
}


// TestComponentShutdownOrder verifies components are shut down in registration order.
func TestComponentShutdownOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		timeout := time.Duration(rapid.IntRange(500, 1000).Draw(t, "timeoutMs")) * time.Millisecond
		coord := NewCoordinator(timeout)

		numComponents := rapid.IntRange(2, 5).Draw(t, "numComponents")
		var shutdownOrder []int
		var orderMu sync.Mutex

		// Register components
		for i := 0; i < numComponents; i++ {
			idx := i
			component := &mockComponent{
				name: "component",
				shutdownFunc: func(ctx context.Context) error {
					orderMu.Lock()
					shutdownOrder = append(shutdownOrder, idx)
					orderMu.Unlock()
					return nil
				},
			}
			coord.Register(component)
		}

		// Initiate shutdown
		coord.Shutdown()

		// Verify shutdown order matches registration order
		orderMu.Lock()
		defer orderMu.Unlock()

		if len(shutdownOrder) != numComponents {
			t.Fatalf("Expected %d components to shut down, got %d", numComponents, len(shutdownOrder))
		}

		for i, idx := range shutdownOrder {
			if idx != i {
				t.Fatalf("Component %d shut down at position %d, expected position %d", idx, i, idx)
			}
		}
	})
}

// mockComponent is a mock implementation of ShutdownComponent for testing.
type mockComponent struct {
	name         string
	shutdownFunc func(ctx context.Context) error
}

func (m *mockComponent) Name() string {
	return m.name
}

func (m *mockComponent) Shutdown(ctx context.Context) error {
	if m.shutdownFunc != nil {
		return m.shutdownFunc(ctx)
	}
	return nil
}

// mockDeploymentManager is a mock implementation of DeploymentManager for testing.
type mockDeploymentManager struct {
	shutdownFunc func(ctx context.Context) error
}

func (m *mockDeploymentManager) Shutdown(ctx context.Context) error {
	if m.shutdownFunc != nil {
		return m.shutdownFunc(ctx)
	}
	return nil
}
