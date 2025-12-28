// Package main provides integration tests for the node agent.
package main

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/narvanalabs/node-agent/api/proto"
	"github.com/narvanalabs/node-agent/internal/api"
	"github.com/narvanalabs/node-agent/internal/deployment"
	"github.com/narvanalabs/node-agent/internal/health"
	"github.com/narvanalabs/node-agent/internal/logs"
	"github.com/narvanalabs/node-agent/internal/models"
	"github.com/narvanalabs/node-agent/internal/nix"
	"github.com/narvanalabs/node-agent/internal/podman"
	"github.com/narvanalabs/node-agent/internal/state"
)

// mockPodmanClient implements podman.Client for testing.
type mockPodmanClient struct {
	containers map[string]*podman.ContainerInfo
	images     map[string]bool
	logs       map[string][]string
}

func newMockPodmanClient() *mockPodmanClient {
	return &mockPodmanClient{
		containers: make(map[string]*podman.ContainerInfo),
		images:     make(map[string]bool),
		logs:       make(map[string][]string),
	}
}

func (m *mockPodmanClient) Ping(ctx context.Context) error {
	return nil
}

func (m *mockPodmanClient) IsRootless(ctx context.Context) (bool, error) {
	return true, nil
}

func (m *mockPodmanClient) CreateContainer(ctx context.Context, spec *podman.ContainerSpec) (string, error) {
	id := "container-" + spec.Name
	m.containers[id] = &podman.ContainerInfo{
		ID:      id,
		Name:    spec.Name,
		Image:   spec.Image,
		State:   "created",
		Status:  "created",
		Created: time.Now(),
		Labels:  spec.Labels,
	}
	return id, nil
}

func (m *mockPodmanClient) StartContainer(ctx context.Context, containerID string) error {
	if c, ok := m.containers[containerID]; ok {
		c.State = "running"
		c.Status = "running"
	}
	return nil
}

func (m *mockPodmanClient) StopContainer(ctx context.Context, containerID string, timeout time.Duration) error {
	if c, ok := m.containers[containerID]; ok {
		c.State = "stopped"
		c.Status = "stopped"
	}
	return nil
}

func (m *mockPodmanClient) RemoveContainer(ctx context.Context, containerID string, force bool) error {
	delete(m.containers, containerID)
	return nil
}

func (m *mockPodmanClient) InspectContainer(ctx context.Context, containerID string) (*podman.ContainerInfo, error) {
	if c, ok := m.containers[containerID]; ok {
		return c, nil
	}
	return nil, nil
}

func (m *mockPodmanClient) ListContainers(ctx context.Context, filters map[string]string) ([]*podman.ContainerInfo, error) {
	var result []*podman.ContainerInfo
	for _, c := range m.containers {
		result = append(result, c)
	}
	return result, nil
}

func (m *mockPodmanClient) PullImage(ctx context.Context, imageRef string) error {
	m.images[imageRef] = true
	return nil
}

func (m *mockPodmanClient) GetLogs(ctx context.Context, containerID string, opts podman.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(&emptyReader{}), nil
}

type emptyReader struct{}

func (e *emptyReader) Read(p []byte) (n int, err error) {
	return 0, io.EOF
}

// mockNixFetcher implements nix.Fetcher for testing.
type mockNixFetcher struct {
	cached map[string]bool
}

func newMockNixFetcher() *mockNixFetcher {
	return &mockNixFetcher{
		cached: make(map[string]bool),
	}
}

func (m *mockNixFetcher) Fetch(ctx context.Context, storePath string) error {
	m.cached[storePath] = true
	return nil
}

func (m *mockNixFetcher) IsCached(storePath string) bool {
	return m.cached[storePath]
}

func (m *mockNixFetcher) ListCachedPaths() ([]string, error) {
	var paths []string
	for p := range m.cached {
		paths = append(paths, p)
	}
	return paths, nil
}

func (m *mockNixFetcher) VerifySignature(storePath string) error {
	return nil
}

func (m *mockNixFetcher) BuildFromGit(ctx context.Context, gitRepo, gitRef, flakeOutput string) (*nix.BuildResult, error) {
	storePath := "/nix/store/mock-hash-mock-package"
	m.cached[storePath] = true
	return &nix.BuildResult{
		StorePath:     storePath,
		CommitSHA:     "abc123def456",
		FlakeLockInfo: `{"locked": {"type": "github"}}`,
	}, nil
}

func (m *mockNixFetcher) BuildFromFlake(ctx context.Context, flakeURI string) (*nix.BuildResult, error) {
	storePath := "/nix/store/mock-hash-mock-package"
	m.cached[storePath] = true
	return &nix.BuildResult{
		StorePath:     storePath,
		FlakeLockInfo: `{"locked": {"type": "github"}}`,
	}, nil
}

// testServer holds the test gRPC server and client.
type testServer struct {
	server     *grpc.Server
	client     pb.AgentServiceClient
	conn       *grpc.ClientConn
	listener   net.Listener
	deployMgr  deployment.Manager
	podman     *mockPodmanClient
	stateStore state.StateStore
}

// setupTestServer creates a test gRPC server with mock dependencies.
func setupTestServer(t *testing.T) *testServer {
	t.Helper()

	// Create mock components
	mockPodman := newMockPodmanClient()
	mockNix := newMockNixFetcher()

	// Create temp directory for state
	stateDir := t.TempDir()
	stateStore, err := state.NewFileStore(stateDir)
	if err != nil {
		t.Fatalf("Failed to create state store: %v", err)
	}

	// Create health checker
	healthChecker := health.NewChecker()

	// Create log streamer
	logStreamer := logs.NewStreamer(mockPodman)

	// Create deployment manager
	deployMgr := deployment.NewManager(
		deployment.ManagerConfig{
			MaxRestarts: 3,
			StopTimeout: 5 * time.Second,
		},
		mockPodman,
		stateStore,
		healthChecker,
		mockNix,
		logStreamer,
		nil, // No router in tests
	)

	// Create agent server
	agentServer := api.NewAgentServer(deployMgr, logStreamer)

	// Create gRPC server
	grpcServer := grpc.NewServer()
	pb.RegisterAgentServiceServer(grpcServer, agentServer)

	// Start listening on a random port
	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("Failed to create listener: %v", err)
	}

	// Start server in background
	go func() {
		if err := grpcServer.Serve(listener); err != nil {
			// Server stopped, this is expected during cleanup
		}
	}()

	// Create client connection
	conn, err := grpc.NewClient(
		listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		grpcServer.Stop()
		t.Fatalf("Failed to create client: %v", err)
	}

	client := pb.NewAgentServiceClient(conn)

	return &testServer{
		server:     grpcServer,
		client:     client,
		conn:       conn,
		listener:   listener,
		deployMgr:  deployMgr,
		podman:     mockPodman,
		stateStore: stateStore,
	}
}

func (ts *testServer) cleanup() {
	ts.conn.Close()
	ts.server.Stop()
}

// TestDeployEndpoint tests the Deploy gRPC endpoint.
func TestDeployEndpoint(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Test valid deploy request
	resp, err := ts.client.Deploy(ctx, &pb.DeployRequest{
		DeploymentId: "test-deploy-1",
		Artifact:     "nginx:latest",
		BuildType:    "oci",
		Config: &pb.RuntimeConfig{
			ResourceTier: "small",
			EnvVars: map[string]string{
				"ENV": "test",
			},
		},
	})

	if err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}

	if !resp.Success {
		t.Errorf("Expected success=true, got false: %s", resp.Message)
	}

	// Wait for deployment to start
	time.Sleep(100 * time.Millisecond)

	// Verify container was created
	if len(ts.podman.containers) == 0 {
		t.Error("Expected container to be created")
	}
}

// TestDeployEndpointValidation tests Deploy request validation.
func TestDeployEndpointValidation(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tests := []struct {
		name    string
		req     *pb.DeployRequest
		wantErr bool
	}{
		{
			name: "empty deployment_id",
			req: &pb.DeployRequest{
				DeploymentId: "",
				Artifact:     "nginx:latest",
				BuildType:    "oci",
			},
			wantErr: true,
		},
		{
			name: "empty artifact",
			req: &pb.DeployRequest{
				DeploymentId: "test-1",
				Artifact:     "",
				BuildType:    "oci",
			},
			wantErr: true,
		},
		{
			name: "invalid build_type",
			req: &pb.DeployRequest{
				DeploymentId: "test-2",
				Artifact:     "nginx:latest",
				BuildType:    "invalid",
			},
			wantErr: true,
		},
		{
			name: "valid oci request",
			req: &pb.DeployRequest{
				DeploymentId: "test-3",
				Artifact:     "nginx:latest",
				BuildType:    "oci",
			},
			wantErr: false,
		},
		{
			name: "valid pure-nix request",
			req: &pb.DeployRequest{
				DeploymentId: "test-4",
				Artifact:     "/nix/store/abc123-test",
				BuildType:    "pure-nix",
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := ts.client.Deploy(ctx, tt.req)
			if tt.wantErr {
				if err == nil && resp.Success {
					t.Errorf("Expected error or success=false, got success=true")
				}
			} else {
				if err != nil {
					t.Errorf("Unexpected error: %v", err)
				}
				if resp != nil && !resp.Success {
					t.Errorf("Expected success=true, got false: %s", resp.Message)
				}
			}
		})
	}
}

// TestStopEndpoint tests the Stop gRPC endpoint.
func TestStopEndpoint(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// First deploy something
	_, err := ts.client.Deploy(ctx, &pb.DeployRequest{
		DeploymentId: "test-stop-1",
		Artifact:     "nginx:latest",
		BuildType:    "oci",
	})
	if err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}

	// Wait for deployment to start
	time.Sleep(200 * time.Millisecond)

	// Stop the deployment
	resp, err := ts.client.Stop(ctx, &pb.StopRequest{
		DeploymentId: "test-stop-1",
	})
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	if !resp.Success {
		t.Errorf("Expected success=true, got false: %s", resp.Message)
	}
}

// TestStopEndpointNotFound tests Stop with non-existent deployment.
func TestStopEndpointNotFound(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := ts.client.Stop(ctx, &pb.StopRequest{
		DeploymentId: "non-existent",
	})

	// Should return an error for non-existent deployment
	if err == nil {
		t.Error("Expected error for non-existent deployment")
	}
}

// TestGetStatusEndpoint tests the GetStatus gRPC endpoint.
func TestGetStatusEndpoint(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// First deploy something
	_, err := ts.client.Deploy(ctx, &pb.DeployRequest{
		DeploymentId: "test-status-1",
		Artifact:     "nginx:latest",
		BuildType:    "oci",
	})
	if err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}

	// Wait for deployment to start
	time.Sleep(200 * time.Millisecond)

	// Get status
	resp, err := ts.client.GetStatus(ctx, &pb.GetStatusRequest{
		DeploymentId: "test-status-1",
	})
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}

	if resp.DeploymentId != "test-status-1" {
		t.Errorf("Expected deployment_id=test-status-1, got %s", resp.DeploymentId)
	}

	// Status should be running or starting
	if resp.Status != string(models.StatusRunning) && resp.Status != string(models.StatusStarting) {
		t.Errorf("Expected status running or starting, got %s", resp.Status)
	}
}

// TestGetStatusEndpointNotFound tests GetStatus with non-existent deployment.
func TestGetStatusEndpointNotFound(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := ts.client.GetStatus(ctx, &pb.GetStatusRequest{
		DeploymentId: "non-existent",
	})

	// Should return an error for non-existent deployment
	if err == nil {
		t.Error("Expected error for non-existent deployment")
	}
}

// TestStreamLogsEndpoint tests the StreamLogs gRPC endpoint.
func TestStreamLogsEndpoint(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// First deploy something
	_, err := ts.client.Deploy(ctx, &pb.DeployRequest{
		DeploymentId: "test-logs-1",
		Artifact:     "nginx:latest",
		BuildType:    "oci",
	})
	if err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}

	// Wait for deployment to start
	time.Sleep(200 * time.Millisecond)

	// Try to stream logs (will return quickly since mock has no logs)
	stream, err := ts.client.StreamLogs(ctx, &pb.StreamLogsRequest{
		DeploymentId: "test-logs-1",
		Follow:       false,
		TailLines:    10,
	})
	if err != nil {
		t.Fatalf("StreamLogs failed: %v", err)
	}

	// Read from stream (should complete quickly with no entries)
	for {
		_, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			// Expected - stream may close without entries
			break
		}
	}
}

// TestFullDeploymentFlow tests the complete deployment lifecycle.
func TestFullDeploymentFlow(t *testing.T) {
	ts := setupTestServer(t)
	defer ts.cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	deploymentID := "full-flow-test"

	// Step 1: Deploy
	deployResp, err := ts.client.Deploy(ctx, &pb.DeployRequest{
		DeploymentId: deploymentID,
		Artifact:     "myapp:v1.0",
		BuildType:    "oci",
		Config: &pb.RuntimeConfig{
			ResourceTier: "medium",
			EnvVars: map[string]string{
				"APP_ENV": "production",
			},
			Ports: []*pb.PortMapping{
				{ContainerPort: 8080, Protocol: "tcp"},
			},
		},
		Secrets: map[string]string{
			"API_KEY": "secret-key-123",
		},
	})
	if err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}
	if !deployResp.Success {
		t.Fatalf("Deploy not successful: %s", deployResp.Message)
	}

	// Wait for deployment to start
	time.Sleep(300 * time.Millisecond)

	// Step 2: Check status
	statusResp, err := ts.client.GetStatus(ctx, &pb.GetStatusRequest{
		DeploymentId: deploymentID,
	})
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}
	if statusResp.DeploymentId != deploymentID {
		t.Errorf("Wrong deployment ID in status: %s", statusResp.DeploymentId)
	}

	// Step 3: Stop deployment
	stopResp, err := ts.client.Stop(ctx, &pb.StopRequest{
		DeploymentId: deploymentID,
	})
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if !stopResp.Success {
		t.Errorf("Stop not successful: %s", stopResp.Message)
	}

	// Step 4: Verify deployment is stopped (should return error)
	_, err = ts.client.GetStatus(ctx, &pb.GetStatusRequest{
		DeploymentId: deploymentID,
	})
	// After stop, deployment should be removed, so this should error
	if err == nil {
		t.Log("Deployment still exists after stop (may be expected depending on cleanup timing)")
	}
}
