package heartbeat

import (
	"context"
	"testing"

	"github.com/narvanalabs/node-agent/internal/nix"
	"github.com/narvanalabs/node-agent/internal/resources"
	"pgregory.net/rapid"
)

// MockResourceCollector implements resources.Collector for testing.
type MockResourceCollector struct {
	metrics *resources.ResourceMetrics
	err     error
}

func (m *MockResourceCollector) Collect() (*resources.ResourceMetrics, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.metrics, nil
}

// MockNixFetcher implements nix.Fetcher for testing.
type MockNixFetcher struct {
	cachedPaths []string
	err         error
}

func (m *MockNixFetcher) Fetch(ctx context.Context, storePath string) error {
	return nil
}

func (m *MockNixFetcher) IsCached(storePath string) bool {
	return false
}

func (m *MockNixFetcher) ListCachedPaths() ([]string, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.cachedPaths, nil
}

func (m *MockNixFetcher) VerifySignature(storePath string) error {
	return nil
}

func (m *MockNixFetcher) BuildFromGit(ctx context.Context, gitRepo, gitRef, flakeOutput string) (*nix.BuildResult, error) {
	return &nix.BuildResult{
		StorePath:     "/nix/store/mock-hash-mock-package",
		CommitSHA:     "abc123def456",
		FlakeLockInfo: `{"locked": {"type": "github"}}`,
	}, nil
}

func (m *MockNixFetcher) BuildFromFlake(ctx context.Context, flakeURI string) (*nix.BuildResult, error) {
	return &nix.BuildResult{
		StorePath:     "/nix/store/mock-hash-mock-package",
		FlakeLockInfo: `{"locked": {"type": "github"}}`,
	}, nil
}

// Ensure MockNixFetcher implements nix.Fetcher
var _ nix.Fetcher = (*MockNixFetcher)(nil)


// **Feature: node-agent, Property 1: Heartbeat contains required information**
// **Validates: Requirements 1.3, 1.4**
func TestHeartbeatContainsRequiredInformation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random resource metrics
		cpuTotal := rapid.Float64Range(1.0, 128.0).Draw(t, "cpuTotal")
		cpuAvailable := rapid.Float64Range(0.0, cpuTotal).Draw(t, "cpuAvailable")
		memTotal := rapid.Int64Range(1024*1024*1024, 256*1024*1024*1024).Draw(t, "memTotal")
		memAvailable := rapid.Int64Range(0, memTotal).Draw(t, "memAvailable")
		diskTotal := rapid.Int64Range(10*1024*1024*1024, 10*1024*1024*1024*1024).Draw(t, "diskTotal")
		diskAvailable := rapid.Int64Range(0, diskTotal).Draw(t, "diskAvailable")

		metrics := &resources.ResourceMetrics{
			CPUTotal:        cpuTotal,
			CPUAvailable:    cpuAvailable,
			MemoryTotal:     memTotal,
			MemoryAvailable: memAvailable,
			DiskTotal:       diskTotal,
			DiskAvailable:   diskAvailable,
		}

		// Generate random cached paths (simulating Pure Nix mode)
		numPaths := rapid.IntRange(0, 10).Draw(t, "numPaths")
		cachedPaths := make([]string, numPaths)
		for i := 0; i < numPaths; i++ {
			// Generate valid-looking Nix store paths
			hash := rapid.StringMatching(`[0-9a-z]{32}`).Draw(t, "hash")
			name := rapid.StringMatching(`[a-z][a-z0-9-]{0,20}`).Draw(t, "name")
			cachedPaths[i] = "/nix/store/" + hash + "-" + name
		}

		// Create mock dependencies
		mockCollector := &MockResourceCollector{metrics: metrics}
		mockFetcher := &MockNixFetcher{cachedPaths: cachedPaths}

		// Generate random node info
		nodeID := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "nodeID")
		hostname := rapid.StringMatching(`[a-z][a-z0-9-]{0,20}`).Draw(t, "hostname")
		address := rapid.StringMatching(`[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}`).Draw(t, "address")
		grpcPort := rapid.IntRange(1024, 65535).Draw(t, "grpcPort")

		config := &Config{
			NodeID:           nodeID,
			Hostname:         hostname,
			Address:          address,
			GRPCPort:         grpcPort,
			ControlPlaneAddr: "http://localhost:8080",
		}

		// Create heartbeat manager
		manager := NewHeartbeatManager(config, mockCollector, mockFetcher)

		// Build heartbeat message
		msg, err := manager.BuildHeartbeatMessage()
		if err != nil {
			t.Fatalf("failed to build heartbeat message: %v", err)
		}

		// Property 1: Heartbeat SHALL contain valid resource metrics (CPU, memory, disk)
		// Requirement 1.3: WHEN sending a Heartbeat THEN the Node_Agent SHALL include 
		// current resource metrics (CPU available, memory available, disk available)
		if msg.NodeInfo.Resources == nil {
			t.Fatal("heartbeat message missing resource metrics")
		}

		// Verify CPU metrics are present and valid
		if msg.NodeInfo.Resources.CPUTotal <= 0 {
			t.Fatalf("invalid CPUTotal: %f", msg.NodeInfo.Resources.CPUTotal)
		}
		if msg.NodeInfo.Resources.CPUAvailable < 0 {
			t.Fatalf("invalid CPUAvailable: %f", msg.NodeInfo.Resources.CPUAvailable)
		}
		if msg.NodeInfo.Resources.CPUAvailable > msg.NodeInfo.Resources.CPUTotal {
			t.Fatalf("CPUAvailable (%f) > CPUTotal (%f)", 
				msg.NodeInfo.Resources.CPUAvailable, msg.NodeInfo.Resources.CPUTotal)
		}

		// Verify memory metrics are present and valid
		if msg.NodeInfo.Resources.MemoryTotal <= 0 {
			t.Fatalf("invalid MemoryTotal: %d", msg.NodeInfo.Resources.MemoryTotal)
		}
		if msg.NodeInfo.Resources.MemoryAvailable < 0 {
			t.Fatalf("invalid MemoryAvailable: %d", msg.NodeInfo.Resources.MemoryAvailable)
		}
		if msg.NodeInfo.Resources.MemoryAvailable > msg.NodeInfo.Resources.MemoryTotal {
			t.Fatalf("MemoryAvailable (%d) > MemoryTotal (%d)", 
				msg.NodeInfo.Resources.MemoryAvailable, msg.NodeInfo.Resources.MemoryTotal)
		}

		// Verify disk metrics are present and valid
		if msg.NodeInfo.Resources.DiskTotal <= 0 {
			t.Fatalf("invalid DiskTotal: %d", msg.NodeInfo.Resources.DiskTotal)
		}
		if msg.NodeInfo.Resources.DiskAvailable < 0 {
			t.Fatalf("invalid DiskAvailable: %d", msg.NodeInfo.Resources.DiskAvailable)
		}
		if msg.NodeInfo.Resources.DiskAvailable > msg.NodeInfo.Resources.DiskTotal {
			t.Fatalf("DiskAvailable (%d) > DiskTotal (%d)", 
				msg.NodeInfo.Resources.DiskAvailable, msg.NodeInfo.Resources.DiskTotal)
		}

		// Property 1 (continued): When operating in Pure_Nix_Mode, heartbeat SHALL include 
		// a list of cached store paths
		// Requirement 1.4: WHEN operating in Pure_Nix_Mode THEN the Node_Agent SHALL 
		// include a list of cached Store_Paths in the Heartbeat message
		if numPaths > 0 {
			if len(msg.NodeInfo.CachedPaths) != numPaths {
				t.Fatalf("expected %d cached paths, got %d", numPaths, len(msg.NodeInfo.CachedPaths))
			}
			// Verify all paths are present
			for i, path := range cachedPaths {
				if msg.NodeInfo.CachedPaths[i] != path {
					t.Fatalf("cached path mismatch at index %d: expected %q, got %q", 
						i, path, msg.NodeInfo.CachedPaths[i])
				}
			}
		}

		// Verify timestamp is present and valid
		if msg.Timestamp <= 0 {
			t.Fatalf("invalid timestamp: %d", msg.Timestamp)
		}

		// Verify node info is complete
		if msg.NodeInfo.ID != nodeID {
			t.Fatalf("node ID mismatch: expected %q, got %q", nodeID, msg.NodeInfo.ID)
		}
		if msg.NodeInfo.Hostname != hostname {
			t.Fatalf("hostname mismatch: expected %q, got %q", hostname, msg.NodeInfo.Hostname)
		}
		if msg.NodeInfo.GRPCPort != grpcPort {
			t.Fatalf("gRPC port mismatch: expected %d, got %d", grpcPort, msg.NodeInfo.GRPCPort)
		}
	})
}
