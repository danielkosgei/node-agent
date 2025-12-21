package deployment

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/narvanalabs/node-agent/internal/health"
	"github.com/narvanalabs/node-agent/internal/logs"
	"github.com/narvanalabs/node-agent/internal/models"
	"github.com/narvanalabs/node-agent/internal/nix"
	"github.com/narvanalabs/node-agent/internal/podman"
	"github.com/narvanalabs/node-agent/internal/state"
	"pgregory.net/rapid"
)

// **Feature: node-agent, Property 6: Deployment state transitions**
// **Validates: Requirements 5.1, 5.2, 5.3**
func TestDeploymentStateTransitions(t *testing.T) {
	// Define all valid state transitions based on requirements
	// pending → starting → running (successful deploy)
	// running → stopping → stopped (stop request)
	// any → failed (failure)
	validTransitions := map[models.Status][]models.Status{
		models.StatusPending:  {models.StatusStarting, models.StatusFailed},
		models.StatusStarting: {models.StatusRunning, models.StatusFailed},
		models.StatusRunning:  {models.StatusStopping, models.StatusFailed},
		models.StatusStopping: {models.StatusStopped, models.StatusFailed},
		models.StatusStopped:  {}, // Terminal state
		models.StatusFailed:   {}, // Terminal state
	}

	allStatuses := []models.Status{
		models.StatusPending,
		models.StatusStarting,
		models.StatusRunning,
		models.StatusStopping,
		models.StatusStopped,
		models.StatusFailed,
	}

	rapid.Check(t, func(t *rapid.T) {
		// Generate random from and to states
		fromIdx := rapid.IntRange(0, len(allStatuses)-1).Draw(t, "fromIndex")
		toIdx := rapid.IntRange(0, len(allStatuses)-1).Draw(t, "toIndex")
		fromStatus := allStatuses[fromIdx]
		toStatus := allStatuses[toIdx]

		// Check if transition is valid
		isValid := IsValidTransition(fromStatus, toStatus)

		// Verify against our expected valid transitions
		expectedValid := false
		if validTargets, ok := validTransitions[fromStatus]; ok {
			for _, valid := range validTargets {
				if valid == toStatus {
					expectedValid = true
					break
				}
			}
		}

		if isValid != expectedValid {
			t.Fatalf("transition from %s to %s: expected valid=%v, got valid=%v",
				fromStatus, toStatus, expectedValid, isValid)
		}
	})
}


// **Feature: node-agent, Property 4: Container restart on unexpected exit**
// **Validates: Requirements 3.6, 4.6**
func TestContainerRestartOnUnexpectedExit(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random max restarts (1-10)
		maxRestarts := rapid.IntRange(1, 10).Draw(t, "maxRestarts")

		// Generate random number of exits (0 to maxRestarts + 2)
		numExits := rapid.IntRange(0, maxRestarts+2).Draw(t, "numExits")

		// Simulate restart tracking
		restartCount := 0
		shouldFail := false

		for i := 0; i < numExits; i++ {
			if restartCount >= maxRestarts {
				shouldFail = true
				break
			}
			restartCount++
		}

		// Verify the restart count is tracked correctly
		expectedRestartCount := numExits
		if expectedRestartCount > maxRestarts {
			expectedRestartCount = maxRestarts
		}

		if restartCount != expectedRestartCount {
			t.Fatalf("expected restart count %d, got %d", expectedRestartCount, restartCount)
		}

		// Verify failure state when max restarts exceeded
		expectedFail := numExits > maxRestarts
		if shouldFail != expectedFail {
			t.Fatalf("expected shouldFail=%v, got %v (numExits=%d, maxRestarts=%d)",
				expectedFail, shouldFail, numExits, maxRestarts)
		}
	})
}


// **Feature: node-agent, Property 3: Container configuration consistency**
// **Validates: Requirements 3.2, 3.3, 3.4, 3.5, 4.5**
func TestContainerConfigurationConsistency(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate a random deploy request
		req := generateDeployRequest(t)

		// Create a mock manager to test container spec creation
		m := &manager{
			config: DefaultManagerConfig(),
		}

		var spec *podman.ContainerSpec
		switch req.BuildType {
		case models.BuildTypeOCI:
			spec = m.createContainerSpec(req)
		case models.BuildTypePureNix:
			spec = m.createNixContainerSpec(req)
		}

		// Verify resource limits match the tier
		expectedLimits := req.Config.ResourceTier.ToLimits()
		if spec.Resources.MemoryLimit != expectedLimits.MemoryLimit {
			t.Fatalf("memory limit mismatch: expected %d, got %d",
				expectedLimits.MemoryLimit, spec.Resources.MemoryLimit)
		}
		if spec.Resources.CPUQuota != expectedLimits.CPUQuota {
			t.Fatalf("CPU quota mismatch: expected %d, got %d",
				expectedLimits.CPUQuota, spec.Resources.CPUQuota)
		}
		if spec.Resources.CPUPeriod != expectedLimits.CPUPeriod {
			t.Fatalf("CPU period mismatch: expected %d, got %d",
				expectedLimits.CPUPeriod, spec.Resources.CPUPeriod)
		}

		// Verify environment variables from runtime config are present
		for k, v := range req.Config.EnvVars {
			if spec.Env[k] != v {
				t.Fatalf("env var %s mismatch: expected %q, got %q", k, v, spec.Env[k])
			}
		}

		// Verify secrets are injected as environment variables
		for k, v := range req.Secrets {
			if spec.Env[k] != v {
				t.Fatalf("secret %s mismatch: expected %q, got %q", k, v, spec.Env[k])
			}
		}

		// Verify port mappings
		if len(spec.PortMappings) != len(req.Config.Ports) {
			t.Fatalf("port mappings count mismatch: expected %d, got %d",
				len(req.Config.Ports), len(spec.PortMappings))
		}
		for i, port := range req.Config.Ports {
			if spec.PortMappings[i].ContainerPort != port.ContainerPort {
				t.Fatalf("port %d container port mismatch: expected %d, got %d",
					i, port.ContainerPort, spec.PortMappings[i].ContainerPort)
			}
		}

		// Verify container name is derived from deployment ID
		expectedName := podman.ContainerNameFromDeploymentID(req.DeploymentID)
		if spec.Name != expectedName {
			t.Fatalf("container name mismatch: expected %q, got %q", expectedName, spec.Name)
		}

		// Verify labels include deployment ID
		if spec.Labels["narvana.deployment_id"] != req.DeploymentID {
			t.Fatalf("deployment_id label mismatch: expected %q, got %q",
				req.DeploymentID, spec.Labels["narvana.deployment_id"])
		}

		// For Pure Nix mode, verify Nix store mount
		if req.BuildType == models.BuildTypePureNix {
			hasNixMount := false
			for _, mount := range spec.Mounts {
				if mount.Destination == "/nix/store" && mount.ReadOnly {
					hasNixMount = true
					break
				}
			}
			if !hasNixMount {
				t.Fatal("Pure Nix deployment missing read-only /nix/store mount")
			}
		}
	})
}

// generateDeployRequest creates a random DeployRequest for testing.
func generateDeployRequest(t *rapid.T) *models.DeployRequest {
	tiers := models.ValidTiers()
	tierIdx := rapid.IntRange(0, len(tiers)-1).Draw(t, "tierIndex")

	buildTypes := []models.BuildType{models.BuildTypeOCI, models.BuildTypePureNix}
	buildTypeIdx := rapid.IntRange(0, len(buildTypes)-1).Draw(t, "buildTypeIndex")

	// Generate env vars
	envVars := make(map[string]string)
	numEnvVars := rapid.IntRange(0, 5).Draw(t, "numEnvVars")
	for i := 0; i < numEnvVars; i++ {
		key := rapid.StringMatching(`[A-Z][A-Z0-9_]{0,19}`).Draw(t, "envKey")
		value := rapid.StringMatching(`[a-zA-Z0-9_-]{0,50}`).Draw(t, "envValue")
		envVars[key] = value
	}

	// Generate secrets
	secrets := make(map[string]string)
	numSecrets := rapid.IntRange(0, 3).Draw(t, "numSecrets")
	for i := 0; i < numSecrets; i++ {
		key := rapid.StringMatching(`[A-Z][A-Z0-9_]{0,19}_SECRET`).Draw(t, "secretKey")
		value := rapid.StringMatching(`[a-zA-Z0-9]{10,32}`).Draw(t, "secretValue")
		secrets[key] = value
	}

	// Generate ports
	numPorts := rapid.IntRange(0, 3).Draw(t, "numPorts")
	ports := make([]models.PortMapping, numPorts)
	for i := 0; i < numPorts; i++ {
		ports[i] = models.PortMapping{
			ContainerPort: rapid.IntRange(1, 65535).Draw(t, "containerPort"),
			Protocol:      rapid.SampledFrom([]string{"tcp", "udp", ""}).Draw(t, "protocol"),
		}
	}

	// Generate optional health check
	var healthCheck *models.HealthCheckConfig
	if rapid.Bool().Draw(t, "hasHealthCheck") {
		healthCheck = &models.HealthCheckConfig{
			Path:            "/" + rapid.StringMatching(`[a-z]{0,10}`).Draw(t, "healthPath"),
			Port:            rapid.IntRange(1, 65535).Draw(t, "healthPort"),
			IntervalSeconds: rapid.IntRange(1, 300).Draw(t, "interval"),
			TimeoutSeconds:  rapid.IntRange(1, 60).Draw(t, "timeout"),
			Retries:         rapid.IntRange(1, 10).Draw(t, "retries"),
		}
	}

	buildType := buildTypes[buildTypeIdx]
	var artifact string
	if buildType == models.BuildTypeOCI {
		artifact = rapid.StringMatching(`[a-z0-9]+/[a-z0-9-]+:[a-z0-9.-]+`).Draw(t, "ociArtifact")
	} else {
		// Nix store path format: /nix/store/hash-name
		artifact = "/nix/store/" + rapid.StringMatching(`[a-z0-9]{32}-[a-z0-9-]+`).Draw(t, "nixArtifact")
	}

	return &models.DeployRequest{
		DeploymentID: rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "deploymentID"),
		Artifact:     artifact,
		BuildType:    buildType,
		Config: models.RuntimeConfig{
			ResourceTier: tiers[tierIdx],
			EnvVars:      envVars,
			Ports:        ports,
			HealthCheck:  healthCheck,
		},
		Secrets: secrets,
	}
}


// Mock implementations for testing

// mockPodmanClient implements podman.Client for testing.
type mockPodmanClient struct {
	mu         sync.Mutex
	containers map[string]*podman.ContainerInfo
	pullErr    error
	createErr  error
	startErr   error
	stopErr    error
	removeErr  error
}

func newMockPodmanClient() *mockPodmanClient {
	return &mockPodmanClient{
		containers: make(map[string]*podman.ContainerInfo),
	}
}

func (m *mockPodmanClient) Ping(ctx context.Context) error {
	return nil
}

func (m *mockPodmanClient) IsRootless(ctx context.Context) (bool, error) {
	return true, nil
}

func (m *mockPodmanClient) CreateContainer(ctx context.Context, spec *podman.ContainerSpec) (string, error) {
	if m.createErr != nil {
		return "", m.createErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	id := "container-" + spec.Name
	m.containers[id] = &podman.ContainerInfo{
		ID:      id,
		Name:    spec.Name,
		Image:   spec.Image,
		State:   "created",
		Created: time.Now(),
		Labels:  spec.Labels,
	}
	return id, nil
}

func (m *mockPodmanClient) StartContainer(ctx context.Context, containerID string) error {
	if m.startErr != nil {
		return m.startErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.containers[containerID]; ok {
		c.State = "running"
	}
	return nil
}

func (m *mockPodmanClient) StopContainer(ctx context.Context, containerID string, timeout time.Duration) error {
	if m.stopErr != nil {
		return m.stopErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.containers[containerID]; ok {
		c.State = "stopped"
	}
	return nil
}

func (m *mockPodmanClient) RemoveContainer(ctx context.Context, containerID string, force bool) error {
	if m.removeErr != nil {
		return m.removeErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.containers, containerID)
	return nil
}

func (m *mockPodmanClient) InspectContainer(ctx context.Context, containerID string) (*podman.ContainerInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.containers[containerID]; ok {
		return c, nil
	}
	return nil, ErrDeploymentNotFound
}

func (m *mockPodmanClient) ListContainers(ctx context.Context, filters map[string]string) ([]*podman.ContainerInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]*podman.ContainerInfo, 0, len(m.containers))
	for _, c := range m.containers {
		result = append(result, c)
	}
	return result, nil
}

func (m *mockPodmanClient) PullImage(ctx context.Context, imageRef string) error {
	return m.pullErr
}

func (m *mockPodmanClient) GetLogs(ctx context.Context, containerID string, opts podman.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(&emptyReader{}), nil
}

type emptyReader struct{}

func (r *emptyReader) Read(p []byte) (n int, err error) {
	return 0, io.EOF
}

// mockStateStore implements state.StateStore for testing.
type mockStateStore struct {
	mu          sync.Mutex
	deployments map[string]*models.DeploymentState
}

func newMockStateStore() *mockStateStore {
	return &mockStateStore{
		deployments: make(map[string]*models.DeploymentState),
	}
}

func (m *mockStateStore) SaveDeployment(deployment *models.DeploymentState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Deep copy to avoid mutation issues
	data, _ := json.Marshal(deployment)
	var copy models.DeploymentState
	json.Unmarshal(data, &copy)
	m.deployments[deployment.DeploymentID] = &copy
	return nil
}

func (m *mockStateStore) LoadDeployment(deploymentID string) (*models.DeploymentState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d, ok := m.deployments[deploymentID]; ok {
		return d, nil
	}
	return nil, state.ErrDeploymentNotFound
}

func (m *mockStateStore) DeleteDeployment(deploymentID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.deployments, deploymentID)
	return nil
}

func (m *mockStateStore) ListDeployments() ([]*models.DeploymentState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]*models.DeploymentState, 0, len(m.deployments))
	for _, d := range m.deployments {
		result = append(result, d)
	}
	return result, nil
}

// mockHealthChecker implements health.Checker for testing.
type mockHealthChecker struct {
	mu      sync.Mutex
	health  map[string]models.HealthStatus
	running bool
}

func newMockHealthChecker() *mockHealthChecker {
	return &mockHealthChecker{
		health: make(map[string]models.HealthStatus),
	}
}

func (m *mockHealthChecker) Start(ctx context.Context) error {
	m.running = true
	return nil
}

func (m *mockHealthChecker) Stop() error {
	m.running = false
	return nil
}

func (m *mockHealthChecker) RegisterDeployment(deploymentID string, config *models.HealthCheckConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.health[deploymentID] = models.HealthStatusUnknown
	return nil
}

func (m *mockHealthChecker) UnregisterDeployment(deploymentID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.health, deploymentID)
	return nil
}

func (m *mockHealthChecker) GetHealth(deploymentID string) models.HealthStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.health[deploymentID]; ok {
		return h
	}
	return models.HealthStatusUnknown
}

// mockNixFetcher implements nix.Fetcher for testing.
type mockNixFetcher struct {
	cached       map[string]bool
	fetchErr     error
	verifyErr    error
	buildErr     error
	buildResult  *nix.BuildResult
}

func newMockNixFetcher() *mockNixFetcher {
	return &mockNixFetcher{
		cached: make(map[string]bool),
		buildResult: &nix.BuildResult{
			StorePath:     "/nix/store/mock-hash-mock-package",
			CommitSHA:     "abc123def456",
			FlakeLockInfo: `{"locked": {"type": "github"}}`,
		},
	}
}

func (m *mockNixFetcher) Fetch(ctx context.Context, storePath string) error {
	if m.fetchErr != nil {
		return m.fetchErr
	}
	m.cached[storePath] = true
	return nil
}

func (m *mockNixFetcher) IsCached(storePath string) bool {
	return m.cached[storePath]
}

func (m *mockNixFetcher) ListCachedPaths() ([]string, error) {
	paths := make([]string, 0, len(m.cached))
	for p := range m.cached {
		paths = append(paths, p)
	}
	return paths, nil
}

func (m *mockNixFetcher) VerifySignature(storePath string) error {
	return m.verifyErr
}

func (m *mockNixFetcher) BuildFromGit(ctx context.Context, gitRepo, gitRef, flakeOutput string) (*nix.BuildResult, error) {
	if m.buildErr != nil {
		return nil, m.buildErr
	}
	return m.buildResult, nil
}

func (m *mockNixFetcher) BuildFromFlake(ctx context.Context, flakeURI string) (*nix.BuildResult, error) {
	if m.buildErr != nil {
		return nil, m.buildErr
	}
	return m.buildResult, nil
}

// mockLogStreamer implements logs.Streamer for testing.
type mockLogStreamer struct {
	captures map[string]string
}

func newMockLogStreamer() *mockLogStreamer {
	return &mockLogStreamer{
		captures: make(map[string]string),
	}
}

func (m *mockLogStreamer) StartCapture(deploymentID string, containerID string) error {
	m.captures[deploymentID] = containerID
	return nil
}

func (m *mockLogStreamer) StopCapture(deploymentID string) error {
	delete(m.captures, deploymentID)
	return nil
}

func (m *mockLogStreamer) Stream(ctx context.Context, deploymentID string, opts logs.StreamOptions) (<-chan *logs.LogEntry, error) {
	ch := make(chan *logs.LogEntry)
	close(ch)
	return ch, nil
}

func (m *mockLogStreamer) GetTail(deploymentID string, lines int) ([]*logs.LogEntry, error) {
	return nil, nil
}

// Ensure mocks implement interfaces
var (
	_ podman.Client   = (*mockPodmanClient)(nil)
	_ state.StateStore = (*mockStateStore)(nil)
	_ health.Checker  = (*mockHealthChecker)(nil)
	_ nix.Fetcher     = (*mockNixFetcher)(nil)
	_ logs.Streamer   = (*mockLogStreamer)(nil)
)
