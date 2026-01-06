// Package deployment provides deployment lifecycle management for the node agent.
package deployment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/narvanalabs/node-agent/internal/health"
	"github.com/narvanalabs/node-agent/internal/logs"
	"github.com/narvanalabs/node-agent/internal/models"
	"github.com/narvanalabs/node-agent/internal/nix"
	"github.com/narvanalabs/node-agent/internal/podman"
	"github.com/narvanalabs/node-agent/internal/router"
	"github.com/narvanalabs/node-agent/internal/state"
)

// StatusReporter reports deployment status changes to the control plane.
type StatusReporter interface {
	// ReportStatus reports a deployment status change.
	ReportStatus(ctx context.Context, deploymentID string, status models.Status, containerID string, errorMessage string) error
}

// NoOpStatusReporter is a no-op implementation of StatusReporter.
type NoOpStatusReporter struct{}

// ReportStatus does nothing.
func (n *NoOpStatusReporter) ReportStatus(ctx context.Context, deploymentID string, status models.Status, containerID string, errorMessage string) error {
	return nil
}

// Common errors returned by DeploymentManager operations.
var (
	ErrDeploymentNotFound     = errors.New("deployment not found")
	ErrInvalidDeploymentID    = errors.New("invalid deployment ID")
	ErrInvalidArtifact        = errors.New("invalid artifact")
	ErrInvalidBuildType       = errors.New("invalid build type")
	ErrInvalidStateTransition = errors.New("invalid state transition")
	ErrMaxRestartsExceeded    = errors.New("maximum restart attempts exceeded")
	ErrShuttingDown           = errors.New("manager is shutting down")
	ErrInvalidSourceType      = errors.New("invalid source type")
	ErrMissingSource          = errors.New("source configuration is required for source-based deployment")
	ErrCapacityExhausted      = errors.New("capacity exhausted: no available deployment slots")
)

// Manager defines the interface for deployment lifecycle management.
type Manager interface {
	// Deploy initiates a new deployment.
	Deploy(ctx context.Context, req *models.DeployRequest) error
	// Stop gracefully stops a deployment.
	Stop(ctx context.Context, deploymentID string) error
	// GetStatus returns the current status of a deployment.
	GetStatus(deploymentID string) (*models.DeploymentStatus, error)
	// ListDeployments returns all deployments.
	ListDeployments() []*models.DeploymentStatus
	// Reconcile reconciles local state with running containers on startup.
	Reconcile(ctx context.Context) error
	// Shutdown gracefully shuts down the manager.
	Shutdown(ctx context.Context) error
	// ActiveDeployments returns the current number of active deployments.
	ActiveDeployments() int32
	// AvailableSlots returns the number of available deployment slots.
	AvailableSlots() int32
	// MaxSlots returns the maximum number of concurrent deployments.
	MaxSlots() int32
	// HasCapacity returns true if there is at least one available slot.
	HasCapacity() bool
	// SetStatusReporter sets the status reporter for reporting status changes to control plane.
	SetStatusReporter(reporter StatusReporter)
}

// ManagerConfig holds configuration for the deployment manager.
type ManagerConfig struct {
	MaxRestarts              int
	StopTimeout              time.Duration
	MaxConcurrentDeployments int
}


// DefaultManagerConfig returns a ManagerConfig with default values.
func DefaultManagerConfig() ManagerConfig {
	return ManagerConfig{
		MaxRestarts:              3,
		StopTimeout:              30 * time.Second,
		MaxConcurrentDeployments: 10,
	}
}

// manager implements the Manager interface.
type manager struct {
	config         ManagerConfig
	podmanClient   podman.Client
	stateStore     state.StateStore
	healthChecker  health.Checker
	nixFetcher     nix.Fetcher
	logStreamer    logs.Streamer
	router         *router.CaddyRouter
	statusReporter StatusReporter

	// deployments tracks active deployments by ID
	deployments map[string]*deploymentContext
	mu          sync.RWMutex

	// capacity tracking
	maxSlots          int32
	activeDeployments int32
	capacityMu        sync.RWMutex

	// shutdown coordination
	shuttingDown bool
	shutdownCh   chan struct{}
	wg           sync.WaitGroup
}

// deploymentContext holds runtime context for a deployment.
type deploymentContext struct {
	state      *models.DeploymentState
	request    *models.DeployRequest // Original deploy request
	cancelFunc context.CancelFunc
	mu         sync.RWMutex
}

// NewManager creates a new deployment manager.
func NewManager(
	config ManagerConfig,
	podmanClient podman.Client,
	stateStore state.StateStore,
	healthChecker health.Checker,
	nixFetcher nix.Fetcher,
	logStreamer logs.Streamer,
	caddyRouter *router.CaddyRouter,
) Manager {
	maxSlots := int32(config.MaxConcurrentDeployments)
	if maxSlots <= 0 {
		maxSlots = 10 // Default to 10 if invalid
	}
	return &manager{
		config:            config,
		podmanClient:      podmanClient,
		stateStore:        stateStore,
		healthChecker:     healthChecker,
		nixFetcher:        nixFetcher,
		router:            caddyRouter,
		logStreamer:       logStreamer,
		statusReporter:    &NoOpStatusReporter{}, // Default to no-op
		deployments:       make(map[string]*deploymentContext),
		maxSlots:          maxSlots,
		activeDeployments: 0,
		shutdownCh:        make(chan struct{}),
	}
}

// SetStatusReporter sets the status reporter for the manager.
// This should be called after creating the manager but before starting deployments.
func (m *manager) SetStatusReporter(reporter StatusReporter) {
	m.statusReporter = reporter
}

// ListDeployments returns all deployments with their current status.
func (m *manager) ListDeployments() []*models.DeploymentStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()

	statuses := make([]*models.DeploymentStatus, 0, len(m.deployments))
	for _, dc := range m.deployments {
		dc.mu.RLock()
		status := &models.DeploymentStatus{
			DeploymentID: dc.state.DeploymentID,
			Status:       dc.state.Status,
			Health:       m.healthChecker.GetHealth(dc.state.DeploymentID),
			StartedAt:    dc.state.CreatedAt,
			UpdatedAt:    dc.state.UpdatedAt,
		}
		dc.mu.RUnlock()
		statuses = append(statuses, status)
	}

	return statuses
}

// ActiveDeployments returns the current number of active deployments.
func (m *manager) ActiveDeployments() int32 {
	m.capacityMu.RLock()
	defer m.capacityMu.RUnlock()
	return m.activeDeployments
}

// AvailableSlots returns the number of available deployment slots.
// This equals MaxSlots - ActiveDeployments.
func (m *manager) AvailableSlots() int32 {
	m.capacityMu.RLock()
	defer m.capacityMu.RUnlock()
	return m.maxSlots - m.activeDeployments
}

// MaxSlots returns the maximum number of concurrent deployments.
func (m *manager) MaxSlots() int32 {
	m.capacityMu.RLock()
	defer m.capacityMu.RUnlock()
	return m.maxSlots
}

// HasCapacity returns true if there is at least one available slot.
func (m *manager) HasCapacity() bool {
	m.capacityMu.RLock()
	defer m.capacityMu.RUnlock()
	return m.activeDeployments < m.maxSlots
}

// reserveSlot attempts to reserve a deployment slot.
// Returns ErrCapacityExhausted if no slots are available.
func (m *manager) reserveSlot() error {
	m.capacityMu.Lock()
	defer m.capacityMu.Unlock()

	if m.activeDeployments >= m.maxSlots {
		return ErrCapacityExhausted
	}

	m.activeDeployments++
	return nil
}

// releaseSlot releases a deployment slot.
// It decrements the active deployment count, but never below zero.
func (m *manager) releaseSlot() {
	m.capacityMu.Lock()
	defer m.capacityMu.Unlock()

	if m.activeDeployments > 0 {
		m.activeDeployments--
	}
}

// GetStatus returns the current status of a deployment.
func (m *manager) GetStatus(deploymentID string) (*models.DeploymentStatus, error) {
	if deploymentID == "" {
		return nil, ErrInvalidDeploymentID
	}

	m.mu.RLock()
	dc, ok := m.deployments[deploymentID]
	m.mu.RUnlock()

	if !ok {
		return nil, ErrDeploymentNotFound
	}

	dc.mu.RLock()
	defer dc.mu.RUnlock()

	return &models.DeploymentStatus{
		DeploymentID: dc.state.DeploymentID,
		Status:       dc.state.Status,
		Health:       m.healthChecker.GetHealth(deploymentID),
		StartedAt:    dc.state.CreatedAt,
		UpdatedAt:    dc.state.UpdatedAt,
	}, nil
}


// Deploy initiates a new deployment.
func (m *manager) Deploy(ctx context.Context, req *models.DeployRequest) error {
	// Validate request
	if err := m.validateDeployRequest(req); err != nil {
		return err
	}

	// Check if shutting down
	m.mu.RLock()
	if m.shuttingDown {
		m.mu.RUnlock()
		return ErrShuttingDown
	}
	m.mu.RUnlock()

	// Check and reserve capacity (Requirement 14.1, 14.2, 14.3)
	if err := m.reserveSlot(); err != nil {
		return err
	}

	// Create initial deployment state
	now := time.Now()
	deployState := &models.DeploymentState{
		DeploymentID: req.DeploymentID,
		Artifact:     req.Artifact,
		BuildType:    req.BuildType,
		Config:       req.Config,
		Status:       models.StatusPending,
		RestartCount: 0,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	// Create deployment context
	deployCtx, cancel := context.WithCancel(context.Background())
	dc := &deploymentContext{
		state:      deployState,
		request:    req,
		cancelFunc: cancel,
	}

	// Register deployment
	m.mu.Lock()
	m.deployments[req.DeploymentID] = dc
	m.mu.Unlock()

	// Persist initial state
	if err := m.stateStore.SaveDeployment(deployState); err != nil {
		m.removeDeployment(req.DeploymentID)
		m.releaseSlot() // Release the reserved slot on failure
		return fmt.Errorf("failed to save deployment state: %w", err)
	}

	// Start deployment in background
	m.wg.Add(1)
	go m.runDeployment(deployCtx, dc, req)

	return nil
}

// validateDeployRequest validates a deploy request.
func (m *manager) validateDeployRequest(req *models.DeployRequest) error {
	if req == nil {
		return ErrInvalidDeploymentID
	}
	if req.DeploymentID == "" {
		return ErrInvalidDeploymentID
	}

	// If source is provided, validate source-based deployment
	if req.Source != nil {
		switch req.Source.SourceType {
		case models.SourceTypeGit:
			if req.Source.GitRepo == "" {
				return fmt.Errorf("%w: git_repo is required for git source", ErrMissingSource)
			}
		case models.SourceTypeFlake:
			if req.Source.FlakeURI == "" {
				return fmt.Errorf("%w: flake_uri is required for flake source", ErrMissingSource)
			}
		case models.SourceTypeImage:
			if req.Source.Image == "" {
				return fmt.Errorf("%w: image is required for image source", ErrMissingSource)
			}
		default:
			return fmt.Errorf("%w: %s", ErrInvalidSourceType, req.Source.SourceType)
		}
		return nil
	}

	// Legacy validation for artifact-based deployment
	if req.Artifact == "" {
		return ErrInvalidArtifact
	}
	if req.BuildType != models.BuildTypeOCI && req.BuildType != models.BuildTypePureNix {
		return ErrInvalidBuildType
	}
	return nil
}

// runDeployment runs the deployment process.
func (m *manager) runDeployment(ctx context.Context, dc *deploymentContext, req *models.DeployRequest) {
	defer m.wg.Done()

	// Transition to starting
	if err := m.transitionState(dc, models.StatusStarting); err != nil {
		m.failDeployment(dc, fmt.Sprintf("failed to transition to starting: %v", err))
		return
	}

	// Clean up any existing container with the same name before creating a new one
	// This handles cases where a previous deployment left a container behind
	containerName := podman.ContainerNameFromDeploymentID(req.DeploymentID)
	if err := m.podmanClient.RemoveContainer(ctx, containerName, true); err != nil {
		// Log but don't fail - the container might not exist
		log.Printf("debug: cleanup of existing container %s: %v", containerName, err)
	}

	var containerID string
	var err error

	// Check if this is a source-based deployment
	if req.Source != nil {
		containerID, err = m.deployFromSource(ctx, dc, req)
	} else {
		// Legacy artifact-based deployment
		switch req.BuildType {
		case models.BuildTypeOCI:
			containerID, err = m.deployOCI(ctx, dc, req)
		case models.BuildTypePureNix:
			containerID, err = m.deployPureNix(ctx, dc, req)
		default:
			err = ErrInvalidBuildType
		}
	}

	if err != nil {
		m.failDeployment(dc, fmt.Sprintf("deployment failed: %v", err))
		return
	}

	// Update container ID
	dc.mu.Lock()
	dc.state.ContainerID = containerID
	dc.state.UpdatedAt = time.Now()
	dc.mu.Unlock()

	// Persist state with container ID
	if err := m.stateStore.SaveDeployment(dc.state); err != nil {
		m.failDeployment(dc, fmt.Sprintf("failed to save deployment state: %v", err))
		return
	}

	// Transition to running
	if err := m.transitionState(dc, models.StatusRunning); err != nil {
		m.failDeployment(dc, fmt.Sprintf("failed to transition to running: %v", err))
		return
	}

	// Register route with Caddy (if router is configured and ports are defined)
	if m.router != nil && len(req.Config.Ports) > 0 {
		// Get the actual host port from the container
		containerInfo, err := m.podmanClient.InspectContainer(ctx, containerID)
		if err != nil {
			log.Printf("warning: failed to inspect container for port mapping (deployment_id=%s): %v", req.DeploymentID, err)
		} else {
			// Find the host port for the configured container port
			containerPort := req.Config.Ports[0].ContainerPort
			var hostPort int
			found := false
			for _, pm := range containerInfo.PortMappings {
				if pm.ContainerPort == containerPort {
					hostPort = pm.HostPort
					found = true
					break
				}
			}

			if found && hostPort > 0 {
				appName := req.AppName
				if appName == "" {
					appName = req.AppID // Fallback to ID if name not set
				}
				if err := m.router.RegisterRoute(ctx, req.DeploymentID, appName, req.ServiceName, hostPort); err != nil {
					log.Printf("warning: failed to register route (deployment_id=%s): %v", req.DeploymentID, err)
				} else {
					url := m.router.GetURL(req.DeploymentID)
					log.Printf("route registered successfully (deployment_id=%s, url=%s, host_port=%d)", req.DeploymentID, url, hostPort)
				}
			} else {
				log.Printf("warning: host port not found for container port (deployment_id=%s, container_port=%d)", req.DeploymentID, containerPort)
			}
		}
	}

	// Start log capture
	if err := m.logStreamer.StartCapture(req.DeploymentID, containerID); err != nil {
		// Log error but don't fail deployment
		fmt.Printf("warning: failed to start log capture for %s: %v\n", req.DeploymentID, err)
	}

	// Register health check if configured
	if req.Config.HealthCheck != nil {
		if err := m.healthChecker.RegisterDeployment(req.DeploymentID, req.Config.HealthCheck); err != nil {
			// Log error but don't fail deployment
			fmt.Printf("warning: failed to register health check for %s: %v\n", req.DeploymentID, err)
		}
	}

	// Monitor container for unexpected exits
	m.monitorContainer(ctx, dc)
}

// deployFromSource handles deployment based on source type.
func (m *manager) deployFromSource(ctx context.Context, dc *deploymentContext, req *models.DeployRequest) (string, error) {
	source := req.Source
	source.ApplyDefaults()

	switch source.SourceType {
	case models.SourceTypeGit:
		return m.deployFromGitSource(ctx, dc, req)
	case models.SourceTypeFlake:
		return m.deployFromFlakeSource(ctx, dc, req)
	case models.SourceTypeImage:
		return m.deployFromImageSource(ctx, dc, req)
	default:
		return "", fmt.Errorf("%w: %s", ErrInvalidSourceType, source.SourceType)
	}
}

// deployFromGitSource handles deployment from a git repository.
func (m *manager) deployFromGitSource(ctx context.Context, dc *deploymentContext, req *models.DeployRequest) (string, error) {
	source := req.Source

	// Build from git source
	buildResult, err := m.nixFetcher.BuildFromGit(ctx, source.GitRepo, source.GitRef, source.FlakeOutput)
	if err != nil {
		return "", fmt.Errorf("failed to build from git: %w", err)
	}

	// Record build info
	dc.mu.Lock()
	dc.state.BuildInfo = &models.BuildInfo{
		CommitSHA:     buildResult.CommitSHA,
		FlakeLockInfo: buildResult.FlakeLockInfo,
		StorePath:     buildResult.StorePath,
	}
	dc.state.Artifact = buildResult.StorePath
	dc.mu.Unlock()

	// Create and start container with the built artifact
	return m.deployNixArtifact(ctx, dc, req, buildResult.StorePath)
}

// deployFromFlakeSource handles deployment from a flake URI.
func (m *manager) deployFromFlakeSource(ctx context.Context, dc *deploymentContext, req *models.DeployRequest) (string, error) {
	source := req.Source

	// Build from flake URI
	buildResult, err := m.nixFetcher.BuildFromFlake(ctx, source.FlakeURI)
	if err != nil {
		return "", fmt.Errorf("failed to build from flake: %w", err)
	}

	// Record build info
	dc.mu.Lock()
	dc.state.BuildInfo = &models.BuildInfo{
		FlakeLockInfo: buildResult.FlakeLockInfo,
		StorePath:     buildResult.StorePath,
	}
	dc.state.Artifact = buildResult.StorePath
	dc.mu.Unlock()

	// Create and start container with the built artifact
	return m.deployNixArtifact(ctx, dc, req, buildResult.StorePath)
}

// deployFromImageSource handles deployment from an OCI image.
func (m *manager) deployFromImageSource(ctx context.Context, dc *deploymentContext, req *models.DeployRequest) (string, error) {
	source := req.Source

	// Pull the image
	if err := m.podmanClient.PullImage(ctx, source.Image); err != nil {
		return "", fmt.Errorf("failed to pull image: %w", err)
	}

	// Record build info (no build, just image pull)
	dc.mu.Lock()
	dc.state.BuildInfo = &models.BuildInfo{
		ImageDigest: source.Image, // TODO: Get actual digest from pull
	}
	dc.state.Artifact = source.Image
	dc.mu.Unlock()

	// Create container spec with merged env vars
	spec := m.createContainerSpecWithEnvMerge(req, source.Image)

	// Create container
	containerID, err := m.podmanClient.CreateContainer(ctx, spec)
	if err != nil {
		return "", fmt.Errorf("failed to create container: %w", err)
	}

	// Start container
	if err := m.podmanClient.StartContainer(ctx, containerID); err != nil {
		// Clean up container on failure
		_ = m.podmanClient.RemoveContainer(ctx, containerID, true)
		return "", fmt.Errorf("failed to start container: %w", err)
	}

	return containerID, nil
}

// deployNixArtifact deploys a Nix store path artifact.
func (m *manager) deployNixArtifact(ctx context.Context, dc *deploymentContext, req *models.DeployRequest, storePath string) (string, error) {
	// Create container spec with Nix store mount and merged env vars
	spec := m.createNixContainerSpecWithEnvMerge(req, storePath)

	// Ensure base image is available
	if err := m.podmanClient.PullImage(ctx, spec.Image); err != nil {
		return "", fmt.Errorf("failed to pull base image: %w", err)
	}

	// Create container
	containerID, err := m.podmanClient.CreateContainer(ctx, spec)
	if err != nil {
		return "", fmt.Errorf("failed to create container: %w", err)
	}

	// Start container
	if err := m.podmanClient.StartContainer(ctx, containerID); err != nil {
		// Clean up container on failure
		_ = m.podmanClient.RemoveContainer(ctx, containerID, true)
		return "", fmt.Errorf("failed to start container: %w", err)
	}

	return containerID, nil
}

// createContainerSpecWithEnvMerge creates a container spec with merged environment variables.
// App-level env vars are merged with service-level env vars, with service-level taking precedence.
func (m *manager) createContainerSpecWithEnvMerge(req *models.DeployRequest, image string) *podman.ContainerSpec {
	// Merge env vars: app-level -> service-level -> secrets
	env := make(map[string]string)

	// First, add app-level env vars
	for k, v := range req.AppEnvVars {
		env[k] = v
	}

	// Then, add service-level env vars (overrides app-level)
	for k, v := range req.Config.EnvVars {
		env[k] = v
	}

	// Finally, add secrets (highest priority)
	for k, v := range req.Secrets {
		env[k] = v
	}

	// Get resource limits
	limits := req.Config.ResourceTier.ToLimits()

	sourceType := ""
	if req.Source != nil {
		sourceType = string(req.Source.SourceType)
	}

	return &podman.ContainerSpec{
		Name:         podman.ContainerNameFromDeploymentID(req.DeploymentID),
		Image:        image,
		Env:          env,
		PortMappings: req.Config.Ports,
		Resources:    limits,
		Labels: map[string]string{
			"narvana.deployment_id": req.DeploymentID,
			"narvana.source_type":   sourceType,
			"narvana.managed":       "true",
		},
	}
}

// createNixContainerSpecWithEnvMerge creates a container spec for Nix deployment with merged env vars.
func (m *manager) createNixContainerSpecWithEnvMerge(req *models.DeployRequest, storePath string) *podman.ContainerSpec {
	// Merge env vars: app-level -> service-level -> secrets
	env := make(map[string]string)

	// Set SSL_CERT_FILE for Go binaries to find CA certificates in Alpine
	env["SSL_CERT_FILE"] = "/etc/ssl/certs/ca-certificates.crt"

	// First, add app-level env vars
	for k, v := range req.AppEnvVars {
		env[k] = v
	}

	// Then, add service-level env vars (overrides app-level)
	for k, v := range req.Config.EnvVars {
		env[k] = v
	}

	// Finally, add secrets (highest priority)
	for k, v := range req.Secrets {
		env[k] = v
	}

	// Get resource limits
	limits := req.Config.ResourceTier.ToLimits()

	// Normalize store path and find the executable in bin/
	normalizedPath := storePath
	if normalizedPath[0] != '/' {
		normalizedPath = "/nix/store/" + normalizedPath
	}
	entryPoint := findExecutableInStorePath(normalizedPath)

	sourceType := ""
	if req.Source != nil {
		sourceType = string(req.Source.SourceType)
	}

	return &podman.ContainerSpec{
		Name:    podman.ContainerNameFromDeploymentID(req.DeploymentID),
		Image:   "docker.io/library/alpine:latest", // Alpine base for Nix (includes CA certificates for TLS)
		Command: []string{entryPoint},
		Env:     env,
		Mounts: []podman.Mount{
			{
				Source:      "/nix/store",
				Destination: "/nix/store",
				Type:        "bind",
				ReadOnly:    true,
			},
		},
		PortMappings: req.Config.Ports, // Only expose ports if explicitly configured
		Resources:    limits,
		Labels: map[string]string{
			"narvana.deployment_id": req.DeploymentID,
			"narvana.source_type":   sourceType,
			"narvana.store_path":    storePath,
			"narvana.managed":       "true",
		},
	}
}


// deployOCI handles OCI container deployment.
func (m *manager) deployOCI(ctx context.Context, dc *deploymentContext, req *models.DeployRequest) (string, error) {
	// Pull the image
	if err := m.podmanClient.PullImage(ctx, req.Artifact); err != nil {
		return "", fmt.Errorf("failed to pull image: %w", err)
	}

	// Create container spec
	spec := m.createContainerSpec(req)

	// Create container
	containerID, err := m.podmanClient.CreateContainer(ctx, spec)
	if err != nil {
		return "", fmt.Errorf("failed to create container: %w", err)
	}

	// Start container
	if err := m.podmanClient.StartContainer(ctx, containerID); err != nil {
		// Clean up container on failure
		_ = m.podmanClient.RemoveContainer(ctx, containerID, true)
		return "", fmt.Errorf("failed to start container: %w", err)
	}

	return containerID, nil
}

// deployPureNix handles Pure Nix deployment.
func (m *manager) deployPureNix(ctx context.Context, dc *deploymentContext, req *models.DeployRequest) (string, error) {
	pathExistsLocally := false

	// Check if the store path already exists locally (e.g., same machine as builder)
	if _, err := os.Stat(req.Artifact); err == nil {
		// Path exists locally, no need to fetch
		log.Printf("Store path %s exists locally, skipping fetch", req.Artifact)
		pathExistsLocally = true
	} else if m.nixFetcher == nil {
		return "", fmt.Errorf("nix fetcher not configured and store path %s not found locally - ensure ATTIC_URL is set or build on same machine", req.Artifact)
	} else {
		// Check if closure is cached
		if !m.nixFetcher.IsCached(req.Artifact) {
			// Fetch from Attic
			log.Printf("Fetching %s from Attic...", req.Artifact)
			if err := m.nixFetcher.Fetch(ctx, req.Artifact); err != nil {
				return "", fmt.Errorf("failed to fetch nix closure: %w", err)
			}
			log.Printf("Successfully fetched %s", req.Artifact)
		}
	}

	// Verify signature (skip if path exists locally and we don't have a fetcher)
	if m.nixFetcher != nil && !pathExistsLocally {
		if err := m.nixFetcher.VerifySignature(req.Artifact); err != nil {
			return "", fmt.Errorf("signature verification failed: %w", err)
		}
	}

	// Create container spec with Nix store mount
	spec := m.createNixContainerSpec(req)

	// Ensure base image is available
	if err := m.podmanClient.PullImage(ctx, spec.Image); err != nil {
		return "", fmt.Errorf("failed to pull base image: %w", err)
	}

	// Create container
	containerID, err := m.podmanClient.CreateContainer(ctx, spec)
	if err != nil {
		return "", fmt.Errorf("failed to create container: %w", err)
	}

	// Start container
	if err := m.podmanClient.StartContainer(ctx, containerID); err != nil {
		// Clean up container on failure
		_ = m.podmanClient.RemoveContainer(ctx, containerID, true)
		return "", fmt.Errorf("failed to start container: %w", err)
	}

	return containerID, nil
}

// createContainerSpec creates a container spec for OCI deployment.
func (m *manager) createContainerSpec(req *models.DeployRequest) *podman.ContainerSpec {
	// Merge env vars and secrets
	env := make(map[string]string)
	for k, v := range req.Config.EnvVars {
		env[k] = v
	}
	for k, v := range req.Secrets {
		env[k] = v
	}

	// Get resource limits
	limits := req.Config.ResourceTier.ToLimits()

	return &podman.ContainerSpec{
		Name:         podman.ContainerNameFromDeploymentID(req.DeploymentID),
		Image:        req.Artifact,
		Env:          env,
		PortMappings: req.Config.Ports,
		Resources:    limits,
		Labels: map[string]string{
			"narvana.deployment_id": req.DeploymentID,
			"narvana.build_type":    string(req.BuildType),
			"narvana.managed":       "true",
		},
	}
}

// createNixContainerSpec creates a container spec for Pure Nix deployment.
func (m *manager) createNixContainerSpec(req *models.DeployRequest) *podman.ContainerSpec {
	// Merge env vars and secrets
	env := make(map[string]string)

	// Set SSL_CERT_FILE for Go binaries to find CA certificates in Alpine
	env["SSL_CERT_FILE"] = "/etc/ssl/certs/ca-certificates.crt"

	for k, v := range req.Config.EnvVars {
		env[k] = v
	}
	for k, v := range req.Secrets {
		env[k] = v
	}

	// Get resource limits
	limits := req.Config.ResourceTier.ToLimits()

	// The artifact is the store path - find the executable in bin/
	storePath := req.Artifact
	if storePath[0] != '/' {
		storePath = "/nix/store/" + storePath
	}
	entryPoint := findExecutableInStorePath(storePath)

	return &podman.ContainerSpec{
		Name:    podman.ContainerNameFromDeploymentID(req.DeploymentID),
		Image:   "docker.io/library/alpine:latest", // Alpine base for Nix (includes CA certificates for TLS)
		Command: []string{entryPoint},
		Env:     env,
		Mounts: []podman.Mount{
			{
				Source:      "/nix/store",
				Destination: "/nix/store",
				Type:        "bind",
				ReadOnly:    true,
			},
		},
		PortMappings: req.Config.Ports, // Only expose ports if explicitly configured
		Resources:    limits,
		Labels: map[string]string{
			"narvana.deployment_id": req.DeploymentID,
			"narvana.build_type":    string(req.BuildType),
			"narvana.store_path":    req.Artifact,
			"narvana.managed":       "true",
		},
	}
}

// findExecutableInStorePath finds the executable in a Nix store path.
// It looks in the bin/ directory and returns the appropriate executable.
// Priority: start-*.sh (for databases) > entrypoint.sh > first non-hidden executable
func findExecutableInStorePath(storePath string) string {
	binDir := filepath.Join(storePath, "bin")
	entries, err := os.ReadDir(binDir)
	if err != nil || len(entries) == 0 {
		// Fallback to the store path itself (shouldn't happen with proper Nix packages)
		return storePath
	}

	// First, look for start-*.sh scripts (preferred for database services)
	// These are the actual startup scripts that work correctly
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "start-") && strings.HasSuffix(entry.Name(), ".sh") {
			return filepath.Join(binDir, entry.Name())
		}
	}

	// Second, look for entrypoint.sh
	entrypointPath := filepath.Join(binDir, "entrypoint.sh")
	if _, err := os.Stat(entrypointPath); err == nil {
		return entrypointPath
	}

	// Third, return the first non-hidden executable
	for _, entry := range entries {
		if !entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			return filepath.Join(binDir, entry.Name())
		}
	}

	// Fallback to the store path itself
	return storePath
}

// classifyExitCode determines the exit type from an exit code.
// Exit code 0 = clean_exit, 1-128 = crash, 129+ = signal (code - 128 = signal number)
// **Validates: Requirements 3.1, 3.2, 3.3**
func classifyExitCode(exitCode int) (exitType string, signal string) {
	switch {
	case exitCode == 0:
		return "clean_exit", ""
	case exitCode >= 1 && exitCode <= 128:
		return "crash", ""
	case exitCode >= 129 && exitCode <= 255:
		signalNum := exitCode - 128
		signalName := signalNumberToName(signalNum)
		return "signal", signalName
	default:
		// For exit codes outside 0-255 range, treat as crash
		return "crash", ""
	}
}

// signalNumberToName converts a signal number to its name.
// Maps common signals: SIGKILL(9), SIGTERM(15), SIGSEGV(11)
func signalNumberToName(signalNum int) string {
	// Map common signals to their names
	signalNames := map[int]string{
		int(syscall.SIGHUP):    "SIGHUP",
		int(syscall.SIGINT):    "SIGINT",
		int(syscall.SIGQUIT):   "SIGQUIT",
		int(syscall.SIGILL):    "SIGILL",
		int(syscall.SIGTRAP):   "SIGTRAP",
		int(syscall.SIGABRT):   "SIGABRT",
		int(syscall.SIGBUS):    "SIGBUS",
		int(syscall.SIGFPE):    "SIGFPE",
		int(syscall.SIGKILL):   "SIGKILL",
		int(syscall.SIGUSR1):   "SIGUSR1",
		int(syscall.SIGSEGV):   "SIGSEGV",
		int(syscall.SIGUSR2):   "SIGUSR2",
		int(syscall.SIGPIPE):   "SIGPIPE",
		int(syscall.SIGALRM):   "SIGALRM",
		int(syscall.SIGTERM):   "SIGTERM",
		int(syscall.SIGCHLD):   "SIGCHLD",
		int(syscall.SIGCONT):   "SIGCONT",
		int(syscall.SIGSTOP):   "SIGSTOP",
		int(syscall.SIGTSTP):   "SIGTSTP",
		int(syscall.SIGTTIN):   "SIGTTIN",
		int(syscall.SIGTTOU):   "SIGTTOU",
		int(syscall.SIGURG):    "SIGURG",
		int(syscall.SIGXCPU):   "SIGXCPU",
		int(syscall.SIGXFSZ):   "SIGXFSZ",
		int(syscall.SIGVTALRM): "SIGVTALRM",
		int(syscall.SIGPROF):   "SIGPROF",
		int(syscall.SIGWINCH):  "SIGWINCH",
		int(syscall.SIGIO):     "SIGIO",
		int(syscall.SIGSYS):    "SIGSYS",
	}

	if name, ok := signalNames[signalNum]; ok {
		return name
	}
	return fmt.Sprintf("SIG%d", signalNum)
}

// truncateOutput limits output to maxLines, keeping the last lines.
// **Validates: Requirements 1.3**
func truncateOutput(output string, maxLines int) string {
	if maxLines <= 0 {
		return ""
	}
	lines := strings.Split(output, "\n")
	if len(lines) <= maxLines {
		return output
	}
	// Keep the last maxLines lines
	return strings.Join(lines[len(lines)-maxLines:], "\n")
}

// demuxDockerStream parses Docker/Podman multiplexed stream format and extracts the log content.
// The stream format has 8-byte headers: 1 byte stream type (1=stdout, 2=stderr), 3 bytes padding, 4 bytes big-endian length.
// Returns the demultiplexed log content as a string.
func demuxDockerStream(data []byte) string {
	var result strings.Builder
	pos := 0

	for pos < len(data) {
		// Check if we have enough bytes for a header
		if pos+8 > len(data) {
			// Not enough bytes for header, append remaining as-is (might be plain text)
			remaining := string(data[pos:])
			if isValidUTF8(remaining) {
				result.WriteString(remaining)
			}
			break
		}

		// Check if this looks like a multiplexed stream header
		// Stream type should be 0 (stdin), 1 (stdout), or 2 (stderr)
		streamType := data[pos]
		if streamType > 2 {
			// Doesn't look like a multiplexed stream, treat as plain text
			remaining := string(data[pos:])
			if isValidUTF8(remaining) {
				result.WriteString(remaining)
			}
			break
		}

		// Parse the 4-byte big-endian length (bytes 4-7)
		length := int(data[pos+4])<<24 | int(data[pos+5])<<16 | int(data[pos+6])<<8 | int(data[pos+7])

		// Sanity check the length
		if length < 0 || length > 1024*1024 { // Max 1MB per message
			// Invalid length, treat remaining as plain text
			remaining := string(data[pos:])
			if isValidUTF8(remaining) {
				result.WriteString(remaining)
			}
			break
		}

		// Move past the header
		pos += 8

		// Extract the message content
		if pos+length > len(data) {
			// Not enough data for the full message, take what we have
			length = len(data) - pos
		}

		if length > 0 {
			content := string(data[pos : pos+length])
			if isValidUTF8(content) {
				result.WriteString(content)
			}
		}

		pos += length
	}

	return result.String()
}

// isValidUTF8 checks if a string contains only valid UTF-8 characters.
func isValidUTF8(s string) bool {
	for i := 0; i < len(s); {
		r, size := decodeRune(s[i:])
		if r == '\uFFFD' && size == 1 {
			return false
		}
		i += size
	}
	return true
}

// decodeRune decodes the first UTF-8 rune from the string.
// Returns the rune and its byte length.
func decodeRune(s string) (rune, int) {
	if len(s) == 0 {
		return '\uFFFD', 0
	}
	b := s[0]
	if b < 0x80 {
		return rune(b), 1
	}
	if b < 0xC0 {
		return '\uFFFD', 1
	}
	if b < 0xE0 {
		if len(s) < 2 {
			return '\uFFFD', 1
		}
		return rune(b&0x1F)<<6 | rune(s[1]&0x3F), 2
	}
	if b < 0xF0 {
		if len(s) < 3 {
			return '\uFFFD', 1
		}
		return rune(b&0x0F)<<12 | rune(s[1]&0x3F)<<6 | rune(s[2]&0x3F), 3
	}
	if len(s) < 4 {
		return '\uFFFD', 1
	}
	return rune(b&0x07)<<18 | rune(s[1]&0x3F)<<12 | rune(s[2]&0x3F)<<6 | rune(s[3]&0x3F), 4
}

// sanitizeUTF8 removes invalid UTF-8 sequences from a string.
func sanitizeUTF8(s string) string {
	var result strings.Builder
	result.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := decodeRune(s[i:])
		if r != '\uFFFD' || size != 1 {
			result.WriteRune(r)
		}
		i += size
	}
	return result.String()
}

// captureCrashDiagnostics fetches container exit info and logs before removal.
// Returns CrashInfo with exit code, signal (if applicable), and last output lines.
// **Validates: Requirements 1.1, 1.2, 1.3, 1.5**
func (m *manager) captureCrashDiagnostics(ctx context.Context, containerID string) *models.CrashInfo {
	crashInfo := &models.CrashInfo{
		CapturedAt: time.Now(),
	}

	// Get container exit code from inspection
	containerInfo, err := m.podmanClient.InspectContainer(ctx, containerID)
	if err != nil {
		log.Printf("warning: failed to inspect container for crash diagnostics (container_id=%s): %v", containerID, err)
		// Use -1 to indicate unknown exit code
		crashInfo.ExitCode = -1
		crashInfo.ExitType = "crash"
	} else {
		crashInfo.ExitCode = containerInfo.ExitCode
		crashInfo.ExitType, crashInfo.Signal = classifyExitCode(containerInfo.ExitCode)
	}

	// Get last 100 lines of container logs
	logsReader, err := m.podmanClient.GetLogs(ctx, containerID, podman.LogOptions{
		Tail: 100,
	})
	if err != nil {
		log.Printf("warning: failed to get container logs for crash diagnostics (container_id=%s): %v", containerID, err)
		crashInfo.LastOutput = fmt.Sprintf("[failed to capture logs: %v]", err)
	} else {
		defer logsReader.Close()
		logBytes, err := io.ReadAll(logsReader)
		if err != nil {
			log.Printf("warning: failed to read container logs for crash diagnostics (container_id=%s): %v", containerID, err)
			crashInfo.LastOutput = fmt.Sprintf("[failed to read logs: %v]", err)
		} else {
			// Demultiplex Docker/Podman stream format and sanitize UTF-8
			logContent := demuxDockerStream(logBytes)
			logContent = sanitizeUTF8(logContent)
			// Truncate to last 100 lines if needed
			crashInfo.LastOutput = truncateOutput(logContent, 100)
		}
	}

	return crashInfo
}


// ValidStateTransitions defines valid state transitions.
var ValidStateTransitions = map[models.Status][]models.Status{
	models.StatusPending:  {models.StatusStarting, models.StatusFailed},
	models.StatusStarting: {models.StatusRunning, models.StatusFailed},
	models.StatusRunning:  {models.StatusStopping, models.StatusFailed},
	models.StatusStopping: {models.StatusStopped, models.StatusFailed},
	models.StatusStopped:  {}, // Terminal state
	models.StatusFailed:   {}, // Terminal state
}

// IsValidTransition checks if a state transition is valid.
func IsValidTransition(from, to models.Status) bool {
	validTargets, ok := ValidStateTransitions[from]
	if !ok {
		return false
	}
	for _, valid := range validTargets {
		if valid == to {
			return true
		}
	}
	return false
}

// transitionState transitions a deployment to a new state.
func (m *manager) transitionState(dc *deploymentContext, newStatus models.Status) error {
	dc.mu.Lock()
	defer dc.mu.Unlock()

	if !IsValidTransition(dc.state.Status, newStatus) {
		return fmt.Errorf("%w: cannot transition from %s to %s",
			ErrInvalidStateTransition, dc.state.Status, newStatus)
	}

	dc.state.Status = newStatus
	dc.state.UpdatedAt = time.Now()

	// Persist state change
	if err := m.stateStore.SaveDeployment(dc.state); err != nil {
		return fmt.Errorf("failed to persist state transition: %w", err)
	}

	// Report status change to control plane (async, don't block on failure)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.statusReporter.ReportStatus(ctx, dc.state.DeploymentID, newStatus, dc.state.ContainerID, ""); err != nil {
			log.Printf("warning: failed to report status change for %s: %v", dc.state.DeploymentID, err)
		}
	}()

	return nil
}

// failDeployment marks a deployment as failed with an error message.
// **Validates: Requirements 1.4, 2.2**
func (m *manager) failDeployment(dc *deploymentContext, message string) {
	dc.mu.Lock()
	dc.state.Status = models.StatusFailed

	// Include last captured output in error message if crash info is available
	// **Validates: Requirements 1.4**
	errorMessage := message
	if dc.state.CrashInfo != nil && dc.state.CrashInfo.LastOutput != "" {
		// Truncate output for error message (keep last 500 chars for readability)
		lastOutput := dc.state.CrashInfo.LastOutput
		if len(lastOutput) > 500 {
			lastOutput = "..." + lastOutput[len(lastOutput)-500:]
		}
		errorMessage = fmt.Sprintf("%s\n\nLast container output:\n%s", message, lastOutput)
	}

	dc.state.ErrorMessage = errorMessage
	dc.state.UpdatedAt = time.Now()
	deploymentID := dc.state.DeploymentID
	containerID := dc.state.ContainerID
	dc.mu.Unlock()

	// Log the failure for debugging
	log.Printf("ERROR deployment failed: deployment_id=%s error=%s", deploymentID, message)

	// Persist failed state (includes CrashInfo)
	_ = m.stateStore.SaveDeployment(dc.state)

	// Report failure to control plane with diagnostics
	// **Validates: Requirements 2.2**
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.statusReporter.ReportStatus(ctx, deploymentID, models.StatusFailed, containerID, errorMessage); err != nil {
			log.Printf("warning: failed to report failure for %s: %v", deploymentID, err)
		}
	}()

	// Release the capacity slot (Requirement 14.4)
	m.releaseSlot()
}

// monitorContainer monitors a container for unexpected exits and handles restarts.
func (m *manager) monitorContainer(ctx context.Context, dc *deploymentContext) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.shutdownCh:
			return
		case <-ticker.C:
			dc.mu.RLock()
			containerID := dc.state.ContainerID
			status := dc.state.Status
			dc.mu.RUnlock()

			// Only monitor running deployments
			if status != models.StatusRunning {
				continue
			}

			// Check container status
			info, err := m.podmanClient.InspectContainer(ctx, containerID)
			if err != nil {
				// Container might have been removed
				m.handleContainerExit(ctx, dc)
				return
			}

			// Check if container has exited
			if info.State == "exited" || info.State == "stopped" || info.State == "dead" {
				m.handleContainerExit(ctx, dc)
				return
			}
		}
	}
}

// handleContainerExit handles an unexpected container exit.
// **Validates: Requirements 1.1, 1.2, 2.1**
func (m *manager) handleContainerExit(ctx context.Context, dc *deploymentContext) {
	dc.mu.Lock()
	restartCount := dc.state.RestartCount
	deploymentID := dc.state.DeploymentID
	artifact := dc.state.Artifact
	buildType := dc.state.BuildType
	config := dc.state.Config
	oldContainerID := dc.state.ContainerID
	dc.mu.Unlock()

	// Capture crash diagnostics BEFORE restart attempt
	// **Validates: Requirements 1.1, 1.2**
	var crashInfo *models.CrashInfo
	if oldContainerID != "" {
		crashInfo = m.captureCrashDiagnostics(ctx, oldContainerID)

		// Store CrashInfo in deployment state
		dc.mu.Lock()
		dc.state.CrashInfo = crashInfo
		dc.state.UpdatedAt = time.Now()
		dc.mu.Unlock()

		// Log exit with diagnostics (exit code, type, truncated output)
		outputPreview := crashInfo.LastOutput
		if len(outputPreview) > 200 {
			outputPreview = outputPreview[:200] + "..."
		}
		if crashInfo.Signal != "" {
			log.Printf("container exit detected: deployment_id=%s exit_code=%d exit_type=%s signal=%s output_preview=%q",
				deploymentID, crashInfo.ExitCode, crashInfo.ExitType, crashInfo.Signal, outputPreview)
		} else {
			log.Printf("container exit detected: deployment_id=%s exit_code=%d exit_type=%s output_preview=%q",
				deploymentID, crashInfo.ExitCode, crashInfo.ExitType, outputPreview)
		}

		// Persist crash info immediately
		// **Validates: Requirements 2.1**
		_ = m.stateStore.SaveDeployment(dc.state)
	}

	// Check if we've exceeded max restarts
	if restartCount >= m.config.MaxRestarts {
		m.failDeployment(dc, fmt.Sprintf("exceeded maximum restart attempts (%d)", m.config.MaxRestarts))
		return
	}

	// Increment restart count
	dc.mu.Lock()
	dc.state.RestartCount++
	dc.state.UpdatedAt = time.Now()
	dc.mu.Unlock()

	// Persist updated restart count
	_ = m.stateStore.SaveDeployment(dc.state)

	// Remove the old container before creating a new one
	// This prevents "container name already in use" errors
	if oldContainerID != "" {
		if err := m.podmanClient.RemoveContainer(ctx, oldContainerID, true); err != nil {
			// Log but don't fail - the container might already be removed
			log.Printf("warning: failed to remove old container %s: %v", oldContainerID, err)
		}
	}

	// Attempt restart
	req := &models.DeployRequest{
		DeploymentID: deploymentID,
		Artifact:     artifact,
		BuildType:    buildType,
		Config:       config,
	}

	var containerID string
	var err error

	switch buildType {
	case models.BuildTypeOCI:
		containerID, err = m.deployOCI(ctx, dc, req)
	case models.BuildTypePureNix:
		containerID, err = m.deployPureNix(ctx, dc, req)
	}

	if err != nil {
		m.failDeployment(dc, fmt.Sprintf("restart failed: %v", err))
		return
	}

	// Update container ID
	dc.mu.Lock()
	dc.state.ContainerID = containerID
	dc.state.UpdatedAt = time.Now()
	dc.mu.Unlock()

	// Persist state
	_ = m.stateStore.SaveDeployment(dc.state)

	// Restart log capture
	_ = m.logStreamer.StartCapture(deploymentID, containerID)

	// Continue monitoring
	go m.monitorContainer(ctx, dc)
}


// Stop gracefully stops a deployment.
func (m *manager) Stop(ctx context.Context, deploymentID string) error {
	if deploymentID == "" {
		return ErrInvalidDeploymentID
	}

	m.mu.RLock()
	dc, ok := m.deployments[deploymentID]
	m.mu.RUnlock()

	if !ok {
		return ErrDeploymentNotFound
	}

	// Transition to stopping
	if err := m.transitionState(dc, models.StatusStopping); err != nil {
		return err
	}

	// Cancel the deployment context to stop monitoring
	if dc.cancelFunc != nil {
		dc.cancelFunc()
	}

	// Stop log capture
	_ = m.logStreamer.StopCapture(deploymentID)

	// Unregister health check
	_ = m.healthChecker.UnregisterDeployment(deploymentID)

	// Stop the container
	dc.mu.RLock()
	containerID := dc.state.ContainerID
	dc.mu.RUnlock()

	if containerID != "" {
		if err := m.podmanClient.StopContainer(ctx, containerID, m.config.StopTimeout); err != nil {
			// Log error but continue with cleanup
			fmt.Printf("warning: failed to stop container %s: %v\n", containerID, err)
		}

		// Remove the container
		if err := m.podmanClient.RemoveContainer(ctx, containerID, true); err != nil {
			// Log error but continue
			fmt.Printf("warning: failed to remove container %s: %v\n", containerID, err)
		}
	}

	// Transition to stopped
	if err := m.transitionState(dc, models.StatusStopped); err != nil {
		return err
	}

	// Remove from state store
	if err := m.stateStore.DeleteDeployment(deploymentID); err != nil {
		// Log error but don't fail
		fmt.Printf("warning: failed to delete deployment state %s: %v\n", deploymentID, err)
	}

	// Remove from active deployments
	m.removeDeployment(deploymentID)

	// Release the capacity slot (Requirement 14.4)
	m.releaseSlot()

	return nil
}

// removeDeployment removes a deployment from the active deployments map.
func (m *manager) removeDeployment(deploymentID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if dc, ok := m.deployments[deploymentID]; ok {
		if dc.cancelFunc != nil {
			dc.cancelFunc()
		}
		delete(m.deployments, deploymentID)
	}
}

// Reconcile reconciles local state with running containers on startup.
func (m *manager) Reconcile(ctx context.Context) error {
	// Load persisted deployments
	persistedDeployments, err := m.stateStore.ListDeployments()
	if err != nil {
		return fmt.Errorf("failed to load persisted deployments: %w", err)
	}

	// List all Narvana-managed containers
	containers, err := m.podmanClient.ListContainers(ctx, map[string]string{
		"label": "narvana.managed=true",
	})
	if err != nil {
		return fmt.Errorf("failed to list containers: %w", err)
	}

	// Build a map of container names to container info
	containerMap := make(map[string]*podman.ContainerInfo)
	for _, c := range containers {
		containerMap[c.Name] = c
	}

	// Reconcile each persisted deployment
	for _, ds := range persistedDeployments {
		containerName := podman.ContainerNameFromDeploymentID(ds.DeploymentID)
		container, exists := containerMap[containerName]

		if !exists {
			// Container doesn't exist - mark deployment as failed if it was running
			// and clean up from state store
			if ds.Status == models.StatusRunning || ds.Status == models.StatusStarting {
				ds.Status = models.StatusFailed
				ds.ErrorMessage = "container not found during reconciliation"
				ds.UpdatedAt = time.Now()
				_ = m.stateStore.SaveDeployment(ds)
			}
			// Clean up failed/stopped deployments from state store
			if ds.Status == models.StatusFailed || ds.Status == models.StatusStopped {
				_ = m.stateStore.DeleteDeployment(ds.DeploymentID)
			}
			continue
		}

		// Container exists - update state and resume management
		deployCtx, cancel := context.WithCancel(context.Background())
		dc := &deploymentContext{
			state:      ds,
			cancelFunc: cancel,
		}

		// Update container ID if different
		if ds.ContainerID != container.ID {
			ds.ContainerID = container.ID
			ds.UpdatedAt = time.Now()
			_ = m.stateStore.SaveDeployment(ds)
		}

		// Register deployment
		m.mu.Lock()
		m.deployments[ds.DeploymentID] = dc
		m.mu.Unlock()

		// Update status based on container state
		switch container.State {
		case "running":
			if ds.Status != models.StatusRunning {
				ds.Status = models.StatusRunning
				ds.UpdatedAt = time.Now()
				_ = m.stateStore.SaveDeployment(ds)
			}
			// Resume log capture
			_ = m.logStreamer.StartCapture(ds.DeploymentID, container.ID)
			// Resume health check if configured
			if ds.Config.HealthCheck != nil {
				_ = m.healthChecker.RegisterDeployment(ds.DeploymentID, ds.Config.HealthCheck)
			}
			// Resume monitoring
			m.wg.Add(1)
			go func(ctx context.Context, dc *deploymentContext) {
				defer m.wg.Done()
				m.monitorContainer(ctx, dc)
			}(deployCtx, dc)

		case "exited", "stopped", "dead":
			// Container has stopped - attempt restart or mark as failed
			m.wg.Add(1)
			go func(ctx context.Context, dc *deploymentContext) {
				defer m.wg.Done()
				m.handleContainerExit(ctx, dc)
			}(deployCtx, dc)
		}

		// Remove from container map (processed)
		delete(containerMap, containerName)
	}

	// Clean up orphaned containers (exist but not tracked)
	for _, container := range containerMap {
		deploymentID := podman.DeploymentIDFromContainerName(container.Name)
		if deploymentID != "" {
			// This is a Narvana container but not tracked - clean it up
			_ = m.podmanClient.StopContainer(ctx, container.ID, 10*time.Second)
			_ = m.podmanClient.RemoveContainer(ctx, container.ID, true)
		}
	}

	// Update capacity tracking based on reconciled deployments (Requirement 14.1)
	m.mu.RLock()
	activeCount := int32(len(m.deployments))
	m.mu.RUnlock()

	m.capacityMu.Lock()
	m.activeDeployments = activeCount
	m.capacityMu.Unlock()

	return nil
}

// Shutdown gracefully shuts down the manager.
func (m *manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return nil
	}
	m.shuttingDown = true
	close(m.shutdownCh)
	m.mu.Unlock()

	// Wait for all goroutines to finish or context to expire
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
