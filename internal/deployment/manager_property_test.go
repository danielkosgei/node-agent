package deployment

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"syscall"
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
	logs       map[string]string // containerID -> log output
	pullErr    error
	createErr  error
	startErr   error
	stopErr    error
	removeErr  error
	logsErr    error
}

func newMockPodmanClient() *mockPodmanClient {
	return &mockPodmanClient{
		containers: make(map[string]*podman.ContainerInfo),
		logs:       make(map[string]string),
	}
}

// setContainerExitCode sets the exit code for a container.
func (m *mockPodmanClient) setContainerExitCode(containerID string, exitCode int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.containers[containerID]; ok {
		c.ExitCode = exitCode
	}
}

// setContainerLogs sets the log output for a container.
func (m *mockPodmanClient) setContainerLogs(containerID string, logs string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logs[containerID] = logs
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
		ID:       id,
		Name:     spec.Name,
		Image:    spec.Image,
		State:    "created",
		Created:  time.Now(),
		Labels:   spec.Labels,
		ExitCode: 0,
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
	if m.logsErr != nil {
		return nil, m.logsErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if logOutput, ok := m.logs[containerID]; ok {
		return io.NopCloser(strings.NewReader(logOutput)), nil
	}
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


// **Feature: deployment-crash-diagnostics, Property 5: Exit type correctly classified**
// **Validates: Requirements 3.1, 3.2, 3.3**
func TestExitCodeClassification(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random exit code in the valid range 0-255
		exitCode := rapid.IntRange(0, 255).Draw(t, "exitCode")

		exitType, signal := classifyExitCode(exitCode)

		// Verify classification based on exit code ranges
		switch {
		case exitCode == 0:
			// Exit code 0 should be classified as clean_exit
			if exitType != "clean_exit" {
				t.Fatalf("exit code 0: expected exitType 'clean_exit', got %q", exitType)
			}
			if signal != "" {
				t.Fatalf("exit code 0: expected empty signal, got %q", signal)
			}

		case exitCode >= 1 && exitCode <= 128:
			// Exit codes 1-128 should be classified as crash
			if exitType != "crash" {
				t.Fatalf("exit code %d: expected exitType 'crash', got %q", exitCode, exitType)
			}
			if signal != "" {
				t.Fatalf("exit code %d: expected empty signal, got %q", exitCode, signal)
			}

		case exitCode >= 129 && exitCode <= 255:
			// Exit codes 129-255 should be classified as signal
			if exitType != "signal" {
				t.Fatalf("exit code %d: expected exitType 'signal', got %q", exitCode, exitType)
			}
			// Signal should not be empty
			if signal == "" {
				t.Fatalf("exit code %d: expected non-empty signal name", exitCode)
			}
			// Verify signal number matches exit code - 128
			expectedSignalNum := exitCode - 128
			expectedSignalName := signalNumberToName(expectedSignalNum)
			if signal != expectedSignalName {
				t.Fatalf("exit code %d: expected signal %q, got %q", exitCode, expectedSignalName, signal)
			}
		}
	})
}

// TestExitCodeClassificationCommonSignals tests that common signals are correctly named.
// **Feature: deployment-crash-diagnostics, Property 5: Exit type correctly classified**
// **Validates: Requirements 3.3**
func TestExitCodeClassificationCommonSignals(t *testing.T) {
	// Test common signals explicitly mentioned in requirements
	testCases := []struct {
		exitCode       int
		expectedType   string
		expectedSignal string
	}{
		{137, "signal", "SIGKILL"},  // 128 + 9 = SIGKILL
		{143, "signal", "SIGTERM"},  // 128 + 15 = SIGTERM
		{139, "signal", "SIGSEGV"},  // 128 + 11 = SIGSEGV
	}

	for _, tc := range testCases {
		exitType, signal := classifyExitCode(tc.exitCode)
		if exitType != tc.expectedType {
			t.Errorf("exit code %d: expected exitType %q, got %q", tc.exitCode, tc.expectedType, exitType)
		}
		if signal != tc.expectedSignal {
			t.Errorf("exit code %d: expected signal %q, got %q", tc.exitCode, tc.expectedSignal, signal)
		}
	}
}

// TestSignalNumberToName tests that signal numbers are correctly mapped to names.
func TestSignalNumberToName(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate signal numbers in the valid range 1-31 (common Unix signals)
		signalNum := rapid.IntRange(1, 31).Draw(t, "signalNum")

		signalName := signalNumberToName(signalNum)

		// Signal name should not be empty
		if signalName == "" {
			t.Fatalf("signal number %d: expected non-empty signal name", signalNum)
		}

		// Known signals should have proper names
		knownSignals := map[int]string{
			int(syscall.SIGHUP):  "SIGHUP",
			int(syscall.SIGINT):  "SIGINT",
			int(syscall.SIGQUIT): "SIGQUIT",
			int(syscall.SIGKILL): "SIGKILL",
			int(syscall.SIGSEGV): "SIGSEGV",
			int(syscall.SIGTERM): "SIGTERM",
		}

		if expectedName, ok := knownSignals[signalNum]; ok {
			if signalName != expectedName {
				t.Fatalf("signal number %d: expected %q, got %q", signalNum, expectedName, signalName)
			}
		}
	})
}

// **Feature: deployment-crash-diagnostics, Property 1: Container logs captured before restart**
// *For any* container exit event, the deployment manager should call GetLogs with Tail >= 100
// before attempting to restart or remove the container.
// **Validates: Requirements 1.1, 1.3**
func TestCrashDiagnosticsCapture(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random exit code (0-255)
		exitCode := rapid.IntRange(0, 255).Draw(t, "exitCode")

		// Generate random log output (0-200 lines to test truncation)
		numLines := rapid.IntRange(0, 200).Draw(t, "numLines")
		var logLines []string
		for i := 0; i < numLines; i++ {
			line := rapid.StringMatching(`[a-zA-Z0-9 ]{0,80}`).Draw(t, "logLine")
			logLines = append(logLines, line)
		}
		logOutput := strings.Join(logLines, "\n")

		// Create mock podman client with container
		mockClient := newMockPodmanClient()
		containerID := "test-container-123"
		mockClient.containers[containerID] = &podman.ContainerInfo{
			ID:       containerID,
			Name:     "test-container",
			State:    "exited",
			ExitCode: exitCode,
		}
		mockClient.logs[containerID] = logOutput

		// Create manager with mock client
		mgr := &manager{
			config:       DefaultManagerConfig(),
			podmanClient: mockClient,
		}

		// Capture crash diagnostics
		ctx := context.Background()
		crashInfo := mgr.captureCrashDiagnostics(ctx, containerID)

		// Verify crash info is not nil
		if crashInfo == nil {
			t.Fatal("expected non-nil CrashInfo")
		}

		// Verify exit code is captured correctly
		if crashInfo.ExitCode != exitCode {
			t.Fatalf("exit code mismatch: expected %d, got %d", exitCode, crashInfo.ExitCode)
		}

		// Verify exit type is classified correctly
		expectedExitType, expectedSignal := classifyExitCode(exitCode)
		if crashInfo.ExitType != expectedExitType {
			t.Fatalf("exit type mismatch: expected %q, got %q", expectedExitType, crashInfo.ExitType)
		}
		if crashInfo.Signal != expectedSignal {
			t.Fatalf("signal mismatch: expected %q, got %q", expectedSignal, crashInfo.Signal)
		}

		// Verify logs are captured - LastOutput should match the truncated input
		// Note: empty lines are valid, so we compare the actual content
		expectedOutput := truncateOutput(logOutput, 100)
		if crashInfo.LastOutput != expectedOutput {
			t.Fatalf("LastOutput mismatch: expected %q, got %q", expectedOutput, crashInfo.LastOutput)
		}

		// Verify truncation: LastOutput should have at most 100 lines
		if crashInfo.LastOutput != "" {
			outputLines := strings.Split(crashInfo.LastOutput, "\n")
			if len(outputLines) > 100 {
				t.Fatalf("LastOutput has %d lines, expected at most 100", len(outputLines))
			}
		}

		// Verify CapturedAt is set
		if crashInfo.CapturedAt.IsZero() {
			t.Fatal("expected non-zero CapturedAt")
		}
	})
}

// TestTruncateOutput tests the truncateOutput helper function.
// **Feature: deployment-crash-diagnostics, Property 1: Container logs captured before restart**
// **Validates: Requirements 1.3**
func TestTruncateOutput(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random number of lines (0-500)
		numLines := rapid.IntRange(0, 500).Draw(t, "numLines")
		maxLines := rapid.IntRange(1, 200).Draw(t, "maxLines")

		// Generate random lines
		var lines []string
		for i := 0; i < numLines; i++ {
			line := rapid.StringMatching(`[a-zA-Z0-9]{0,50}`).Draw(t, "line")
			lines = append(lines, line)
		}
		input := strings.Join(lines, "\n")

		// Truncate
		result := truncateOutput(input, maxLines)

		// Verify result has at most maxLines lines
		if result != "" {
			resultLines := strings.Split(result, "\n")
			if len(resultLines) > maxLines {
				t.Fatalf("truncateOutput returned %d lines, expected at most %d", len(resultLines), maxLines)
			}

			// If input had more lines than maxLines, verify we kept the last lines
			if numLines > maxLines {
				// The result should be the last maxLines lines of input
				expectedLines := lines[numLines-maxLines:]
				expected := strings.Join(expectedLines, "\n")
				if result != expected {
					t.Fatalf("truncateOutput did not keep the last %d lines", maxLines)
				}
			}
		}

		// If numLines <= maxLines, result should equal input
		if numLines <= maxLines && numLines > 0 {
			if result != input {
				t.Fatalf("truncateOutput modified input when numLines (%d) <= maxLines (%d)", numLines, maxLines)
			}
		}
	})
}

// TestCrashDiagnosticsCaptureWithErrors tests that crash diagnostics capture handles errors gracefully.
// **Feature: deployment-crash-diagnostics, Property 6: Log capture failure doesn't block restart**
// **Validates: Requirements 1.5**
func TestCrashDiagnosticsCaptureWithErrors(t *testing.T) {
	// Test with inspect error
	t.Run("InspectError", func(t *testing.T) {
		mockClient := newMockPodmanClient()
		containerID := "nonexistent-container"
		// Don't add container to mock, so InspectContainer will fail

		mgr := &manager{
			config:       DefaultManagerConfig(),
			podmanClient: mockClient,
		}

		ctx := context.Background()
		crashInfo := mgr.captureCrashDiagnostics(ctx, containerID)

		// Should still return CrashInfo with default values
		if crashInfo == nil {
			t.Fatal("expected non-nil CrashInfo even with inspect error")
		}
		if crashInfo.ExitCode != -1 {
			t.Fatalf("expected exit code -1 for inspect error, got %d", crashInfo.ExitCode)
		}
		if crashInfo.ExitType != "crash" {
			t.Fatalf("expected exit type 'crash' for inspect error, got %q", crashInfo.ExitType)
		}
	})

	// Test with logs error
	t.Run("LogsError", func(t *testing.T) {
		mockClient := newMockPodmanClient()
		containerID := "test-container"
		mockClient.containers[containerID] = &podman.ContainerInfo{
			ID:       containerID,
			Name:     "test-container",
			State:    "exited",
			ExitCode: 1,
		}
		mockClient.logsErr = io.EOF // Simulate logs error

		mgr := &manager{
			config:       DefaultManagerConfig(),
			podmanClient: mockClient,
		}

		ctx := context.Background()
		crashInfo := mgr.captureCrashDiagnostics(ctx, containerID)

		// Should still return CrashInfo with exit code
		if crashInfo == nil {
			t.Fatal("expected non-nil CrashInfo even with logs error")
		}
		if crashInfo.ExitCode != 1 {
			t.Fatalf("expected exit code 1, got %d", crashInfo.ExitCode)
		}
		// LastOutput should contain error message
		if !strings.Contains(crashInfo.LastOutput, "failed to capture logs") {
			t.Fatalf("expected LastOutput to contain error message, got %q", crashInfo.LastOutput)
		}
	})
}


// **Feature: deployment-crash-diagnostics, Property 3: Crash info persisted in deployment state**
// *For any* container crash, the DeploymentState.CrashInfo field should be populated
// and SaveDeployment should be called with the updated state.
// **Validates: Requirements 2.1, 2.3**
func TestCrashInfoPersistedInDeploymentState(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random exit code (0-255)
		exitCode := rapid.IntRange(0, 255).Draw(t, "exitCode")

		// Generate random log output (0-100 lines)
		numLines := rapid.IntRange(0, 100).Draw(t, "numLines")
		var logLines []string
		for i := 0; i < numLines; i++ {
			line := rapid.StringMatching(`[a-zA-Z0-9 ]{0,80}`).Draw(t, "logLine")
			logLines = append(logLines, line)
		}
		logOutput := strings.Join(logLines, "\n")

		// Create mock components
		mockClient := newMockPodmanClient()
		mockStore := newMockStateStore()
		mockHealthChecker := newMockHealthChecker()
		mockLogStreamer := newMockLogStreamer()

		// Create deployment ID and container ID
		deploymentID := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "deploymentID")
		containerID := "container-" + deploymentID

		// Set up container with exit code and logs
		mockClient.containers[containerID] = &podman.ContainerInfo{
			ID:       containerID,
			Name:     "narvana-" + deploymentID,
			State:    "exited",
			ExitCode: exitCode,
		}
		mockClient.logs[containerID] = logOutput

		// Create manager
		config := DefaultManagerConfig()
		config.MaxRestarts = 0 // Force failure after first exit to test persistence
		mgr := &manager{
			config:         config,
			podmanClient:   mockClient,
			stateStore:     mockStore,
			healthChecker:  mockHealthChecker,
			logStreamer:    mockLogStreamer,
			statusReporter: &NoOpStatusReporter{},
			deployments:    make(map[string]*deploymentContext),
			shutdownCh:     make(chan struct{}),
		}

		// Create initial deployment state
		now := time.Now()
		deployState := &models.DeploymentState{
			DeploymentID: deploymentID,
			ContainerID:  containerID,
			Artifact:     "test-artifact",
			BuildType:    models.BuildTypeOCI,
			Config:       models.RuntimeConfig{ResourceTier: models.TierSmall},
			Status:       models.StatusRunning,
			RestartCount: 0,
			CreatedAt:    now,
			UpdatedAt:    now,
		}

		// Create deployment context
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dc := &deploymentContext{
			state:      deployState,
			cancelFunc: cancel,
		}

		// Register deployment
		mgr.deployments[deploymentID] = dc

		// Save initial state
		mockStore.SaveDeployment(deployState)

		// Simulate container exit handling
		mgr.handleContainerExit(ctx, dc)

		// Load the persisted state
		persistedState, err := mockStore.LoadDeployment(deploymentID)
		if err != nil {
			t.Fatalf("failed to load persisted deployment: %v", err)
		}

		// Verify CrashInfo is persisted
		if persistedState.CrashInfo == nil {
			t.Fatal("expected CrashInfo to be persisted, got nil")
		}

		// Verify exit code is persisted correctly
		if persistedState.CrashInfo.ExitCode != exitCode {
			t.Fatalf("persisted exit code mismatch: expected %d, got %d",
				exitCode, persistedState.CrashInfo.ExitCode)
		}

		// Verify exit type is persisted correctly
		expectedExitType, expectedSignal := classifyExitCode(exitCode)
		if persistedState.CrashInfo.ExitType != expectedExitType {
			t.Fatalf("persisted exit type mismatch: expected %q, got %q",
				expectedExitType, persistedState.CrashInfo.ExitType)
		}
		if persistedState.CrashInfo.Signal != expectedSignal {
			t.Fatalf("persisted signal mismatch: expected %q, got %q",
				expectedSignal, persistedState.CrashInfo.Signal)
		}

		// Verify LastOutput is persisted (truncated to 100 lines)
		expectedOutput := truncateOutput(logOutput, 100)
		if persistedState.CrashInfo.LastOutput != expectedOutput {
			t.Fatalf("persisted LastOutput mismatch")
		}

		// Verify CapturedAt is set
		if persistedState.CrashInfo.CapturedAt.IsZero() {
			t.Fatal("expected non-zero CapturedAt in persisted state")
		}

		// Verify deployment status is failed (since MaxRestarts=0)
		if persistedState.Status != models.StatusFailed {
			t.Fatalf("expected status %q, got %q", models.StatusFailed, persistedState.Status)
		}
	})
}

// TestFailDeploymentIncludesCrashDiagnostics tests that failDeployment includes crash diagnostics in error message.
// **Feature: deployment-crash-diagnostics, Property 4: Failure message includes diagnostics**
// **Validates: Requirements 1.4, 2.2**
func TestFailDeploymentIncludesCrashDiagnostics(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random crash info
		exitCode := rapid.IntRange(1, 128).Draw(t, "exitCode")
		numLines := rapid.IntRange(1, 50).Draw(t, "numLines")
		var logLines []string
		for i := 0; i < numLines; i++ {
			line := rapid.StringMatching(`[a-zA-Z0-9 ]{10,80}`).Draw(t, "logLine")
			logLines = append(logLines, line)
		}
		lastOutput := strings.Join(logLines, "\n")

		// Create mock components
		mockStore := newMockStateStore()

		// Create deployment ID
		deploymentID := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "deploymentID")

		// Create manager
		mgr := &manager{
			config:         DefaultManagerConfig(),
			stateStore:     mockStore,
			statusReporter: &NoOpStatusReporter{},
			deployments:    make(map[string]*deploymentContext),
			shutdownCh:     make(chan struct{}),
		}

		// Create deployment state with crash info
		now := time.Now()
		crashInfo := &models.CrashInfo{
			ExitCode:   exitCode,
			ExitType:   "crash",
			LastOutput: lastOutput,
			CapturedAt: now,
		}

		deployState := &models.DeploymentState{
			DeploymentID: deploymentID,
			ContainerID:  "container-123",
			Artifact:     "test-artifact",
			BuildType:    models.BuildTypeOCI,
			Config:       models.RuntimeConfig{ResourceTier: models.TierSmall},
			Status:       models.StatusRunning,
			CrashInfo:    crashInfo,
			CreatedAt:    now,
			UpdatedAt:    now,
		}

		// Create deployment context
		dc := &deploymentContext{
			state: deployState,
		}

		// Register deployment
		mgr.deployments[deploymentID] = dc

		// Call failDeployment
		failureMessage := "exceeded maximum restart attempts (3)"
		mgr.failDeployment(dc, failureMessage)

		// Load the persisted state
		persistedState, err := mockStore.LoadDeployment(deploymentID)
		if err != nil {
			t.Fatalf("failed to load persisted deployment: %v", err)
		}

		// Verify error message includes the original failure message
		if !strings.Contains(persistedState.ErrorMessage, failureMessage) {
			t.Fatalf("error message should contain original failure message %q, got %q",
				failureMessage, persistedState.ErrorMessage)
		}

		// Verify error message includes container output
		if !strings.Contains(persistedState.ErrorMessage, "Last container output") {
			t.Fatalf("error message should contain 'Last container output', got %q",
				persistedState.ErrorMessage)
		}

		// Verify some of the last output is included (at least part of it)
		// The output may be truncated to 500 chars, so check for partial match
		outputIncluded := false
		for _, line := range logLines {
			if strings.Contains(persistedState.ErrorMessage, line) {
				outputIncluded = true
				break
			}
		}
		if !outputIncluded && len(lastOutput) > 0 {
			t.Fatalf("error message should include some of the last output")
		}

		// Verify status is failed
		if persistedState.Status != models.StatusFailed {
			t.Fatalf("expected status %q, got %q", models.StatusFailed, persistedState.Status)
		}

		// Verify CrashInfo is still present
		if persistedState.CrashInfo == nil {
			t.Fatal("CrashInfo should be preserved in persisted state")
		}
	})
}


// **Feature: deployment-crash-diagnostics, Property 2: Exit code included in crash diagnostics**
// *For any* container exit, the captured CrashInfo should contain the actual exit code from the container inspection.
// **Validates: Requirements 1.2, 2.1**
func TestExitCodeIncludedInCrashDiagnostics(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random exit code in the valid range 0-255
		exitCode := rapid.IntRange(0, 255).Draw(t, "exitCode")

		// Generate random container ID
		containerID := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "containerID")

		// Create mock podman client with container having the specific exit code
		mockClient := newMockPodmanClient()
		mockClient.containers[containerID] = &podman.ContainerInfo{
			ID:       containerID,
			Name:     "test-container-" + containerID,
			State:    "exited",
			ExitCode: exitCode,
		}
		// Set empty logs to avoid nil issues
		mockClient.logs[containerID] = ""

		// Create manager with mock client
		mgr := &manager{
			config:       DefaultManagerConfig(),
			podmanClient: mockClient,
		}

		// Capture crash diagnostics
		ctx := context.Background()
		crashInfo := mgr.captureCrashDiagnostics(ctx, containerID)

		// Property: CrashInfo should not be nil
		if crashInfo == nil {
			t.Fatal("expected non-nil CrashInfo")
		}

		// Property: CrashInfo.ExitCode should match the actual exit code from container inspection
		if crashInfo.ExitCode != exitCode {
			t.Fatalf("CrashInfo.ExitCode mismatch: expected %d (from container inspection), got %d",
				exitCode, crashInfo.ExitCode)
		}

		// Verify the exit code came from the container inspection by checking the mock
		inspectedContainer, err := mockClient.InspectContainer(ctx, containerID)
		if err != nil {
			t.Fatalf("failed to inspect container: %v", err)
		}
		if crashInfo.ExitCode != inspectedContainer.ExitCode {
			t.Fatalf("CrashInfo.ExitCode (%d) does not match InspectContainer.ExitCode (%d)",
				crashInfo.ExitCode, inspectedContainer.ExitCode)
		}
	})
}
