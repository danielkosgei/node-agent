// Package models defines the core data types for the node agent.
package models

import (
	"fmt"
	"runtime"
	"strings"
	"time"
)

// BuildType represents the type of deployment build.
type BuildType string

const (
	// BuildTypeOCI represents an OCI container image deployment.
	BuildTypeOCI BuildType = "oci"
	// BuildTypePureNix represents a pure Nix closure deployment.
	BuildTypePureNix BuildType = "pure-nix"
)

// SourceType represents the type of source for a service.
type SourceType string

const (
	// SourceTypeGit represents a git repository built via Nix flake.
	SourceTypeGit SourceType = "git"
	// SourceTypeFlake represents a direct flake URI (e.g., nixpkgs#redis).
	SourceTypeFlake SourceType = "flake"
	// SourceTypeImage represents a pre-built OCI image.
	SourceTypeImage SourceType = "image"
)

// ServiceSource contains the source configuration for a service deployment.
type ServiceSource struct {
	// SourceType indicates which source type is configured
	SourceType SourceType `json:"source_type"`

	// Git source fields (SourceTypeGit)
	GitRepo     string `json:"git_repo,omitempty"`
	GitRef      string `json:"git_ref,omitempty"`
	FlakeOutput string `json:"flake_output,omitempty"`

	// Flake source (SourceTypeFlake)
	FlakeURI string `json:"flake_uri,omitempty"`

	// Image source (SourceTypeImage)
	Image string `json:"image,omitempty"`
}

// GetCurrentSystem returns the Nix system string for the current platform.
func GetCurrentSystem() string {
	switch runtime.GOARCH {
	case "amd64":
		switch runtime.GOOS {
		case "linux":
			return "x86_64-linux"
		case "darwin":
			return "x86_64-darwin"
		}
	case "arm64":
		switch runtime.GOOS {
		case "linux":
			return "aarch64-linux"
		case "darwin":
			return "aarch64-darwin"
		}
	}
	return "x86_64-linux" // default
}

// BuildFlakeURI constructs a flake URI for git sources.
// For git sources, this combines git_repo, git_ref, and flake_output.
// For flake sources, this returns the flake_uri directly.
func (s *ServiceSource) BuildFlakeURI() string {
	switch s.SourceType {
	case SourceTypeGit:
		return buildFlakeURIFromGit(s.GitRepo, s.GitRef, s.FlakeOutput)
	case SourceTypeFlake:
		return s.FlakeURI
	default:
		return ""
	}
}

// buildFlakeURIFromGit constructs a Nix flake URI from git repo components.
func buildFlakeURIFromGit(gitRepo, gitRef, flakeOutput string) string {
	// Handle different git host formats
	repo := gitRepo

	// Remove protocol prefix if present
	repo = strings.TrimPrefix(repo, "https://")
	repo = strings.TrimPrefix(repo, "http://")

	// Convert to flake URI format based on host
	var flakeRef string
	switch {
	case strings.HasPrefix(repo, "github.com/"):
		// github.com/owner/repo -> github:owner/repo
		path := strings.TrimPrefix(repo, "github.com/")
		path = strings.TrimSuffix(path, ".git")
		flakeRef = fmt.Sprintf("github:%s", path)
	case strings.HasPrefix(repo, "gitlab.com/"):
		// gitlab.com/owner/repo -> gitlab:owner/repo
		path := strings.TrimPrefix(repo, "gitlab.com/")
		path = strings.TrimSuffix(path, ".git")
		flakeRef = fmt.Sprintf("gitlab:%s", path)
	default:
		// Generic git URL -> git+https://...
		flakeRef = fmt.Sprintf("git+https://%s", repo)
	}

	// Append git ref if not "main" or "master"
	if gitRef != "" && gitRef != "main" && gitRef != "master" {
		flakeRef = fmt.Sprintf("%s/%s", flakeRef, gitRef)
	}

	// Append flake output
	if flakeOutput != "" {
		flakeRef = fmt.Sprintf("%s#%s", flakeRef, flakeOutput)
	}

	return flakeRef
}

// ApplyDefaults applies default values for git source fields.
func (s *ServiceSource) ApplyDefaults() {
	if s.SourceType == SourceTypeGit {
		if s.GitRef == "" {
			s.GitRef = "main"
		}
		if s.FlakeOutput == "" {
			s.FlakeOutput = fmt.Sprintf("packages.%s.default", GetCurrentSystem())
		}
	}
}

// Status represents the current state of a deployment.
type Status string

const (
	StatusPending  Status = "pending"
	StatusStarting Status = "starting"
	StatusRunning  Status = "running"
	StatusStopping Status = "stopping"
	StatusStopped  Status = "stopped"
	StatusFailed   Status = "failed"
)

// HealthStatus represents the health state of a deployment.
type HealthStatus string

const (
	HealthStatusHealthy   HealthStatus = "healthy"
	HealthStatusUnhealthy HealthStatus = "unhealthy"
	HealthStatusUnknown   HealthStatus = "unknown"
)

// PortMapping defines a port mapping between container and host.
type PortMapping struct {
	ContainerPort int    `json:"container_port"`
	HostPort      int    `json:"host_port,omitempty"`
	Protocol      string `json:"protocol,omitempty"` // tcp or udp, defaults to tcp
}

// HealthCheckConfig defines health check parameters for a deployment.
type HealthCheckConfig struct {
	Path            string `json:"path"`
	Port            int    `json:"port"`
	IntervalSeconds int    `json:"interval_seconds"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
	Retries         int    `json:"retries"`
}


// RuntimeConfig defines the runtime configuration for a deployment.
type RuntimeConfig struct {
	ResourceTier ResourceTier       `json:"resource_tier"`
	EnvVars      map[string]string  `json:"env_vars,omitempty"`
	Ports        []PortMapping      `json:"ports,omitempty"`
	HealthCheck  *HealthCheckConfig `json:"health_check,omitempty"`
}

// CrashInfo holds diagnostic information about a container crash.
type CrashInfo struct {
	ExitCode   int       `json:"exit_code"`
	Signal     string    `json:"signal,omitempty"`      // e.g., "SIGKILL", "SIGTERM"
	ExitType   string    `json:"exit_type"`             // "crash", "clean_exit", "signal"
	LastOutput string    `json:"last_output,omitempty"` // Last N lines of stdout/stderr
	CapturedAt time.Time `json:"captured_at"`
}

// DeploymentState represents the persisted state of a deployment.
type DeploymentState struct {
	DeploymentID string        `json:"deployment_id"`
	ContainerID  string        `json:"container_id"`
	Artifact     string        `json:"artifact"`
	BuildType    BuildType     `json:"build_type"`
	Config       RuntimeConfig `json:"config"`
	Status       Status        `json:"status"`
	RestartCount int           `json:"restart_count"`
	CreatedAt    time.Time     `json:"created_at"`
	UpdatedAt    time.Time     `json:"updated_at"`

	// BuildInfo contains information about the build result
	BuildInfo *BuildInfo `json:"build_info,omitempty"`

	// ErrorMessage contains error details if the deployment failed
	ErrorMessage string `json:"error_message,omitempty"`

	// CrashInfo contains diagnostic information from the last container crash
	CrashInfo *CrashInfo `json:"crash_info,omitempty"`
}

// DeploymentStatus represents the current status of a deployment for API responses.
type DeploymentStatus struct {
	DeploymentID string       `json:"deployment_id"`
	Status       Status       `json:"status"`
	Health       HealthStatus `json:"health"`
	Message      string       `json:"message,omitempty"`
	StartedAt    time.Time    `json:"started_at,omitempty"`
	UpdatedAt    time.Time    `json:"updated_at"`
}

// DeployRequest represents a request to deploy an application.
type DeployRequest struct {
	DeploymentID string            `json:"deployment_id"`
	AppID        string            `json:"app_id"`
	AppName      string            `json:"app_name"`
	ServiceName  string            `json:"service_name"`
	Artifact     string            `json:"artifact"`
	BuildType    BuildType         `json:"build_type"`
	Config       RuntimeConfig     `json:"config"`
	Secrets      map[string]string `json:"secrets,omitempty"`

	// Source configuration for the service
	Source *ServiceSource `json:"source,omitempty"`

	// AppEnvVars contains app-level environment variables to merge with service-level
	AppEnvVars map[string]string `json:"app_env_vars,omitempty"`
}

// BuildInfo contains information about the build result.
type BuildInfo struct {
	// CommitSHA is the resolved git commit SHA for git sources
	CommitSHA string `json:"commit_sha,omitempty"`
	// FlakeLockInfo contains flake lock information for flake sources
	FlakeLockInfo string `json:"flake_lock_info,omitempty"`
	// StorePath is the Nix store path for the built artifact
	StorePath string `json:"store_path,omitempty"`
	// ImageDigest is the image digest for OCI images
	ImageDigest string `json:"image_digest,omitempty"`
}


// ResourceTier represents predefined resource allocation levels.
type ResourceTier string

const (
	TierNano   ResourceTier = "nano"
	TierSmall  ResourceTier = "small"
	TierMedium ResourceTier = "medium"
	TierLarge  ResourceTier = "large"
	TierXLarge ResourceTier = "xlarge"
)

// ResourceLimits defines the resource constraints for a container.
type ResourceLimits struct {
	MemoryLimit int64 `json:"memory_limit"` // bytes
	CPUQuota    int64 `json:"cpu_quota"`    // microseconds per period
	CPUPeriod   int64 `json:"cpu_period"`   // microseconds (default 100000)
}

// ToLimits converts a ResourceTier to its corresponding ResourceLimits.
// The mapping is:
//   - nano:   256MB memory, 0.25 CPU (25000/100000)
//   - small:  512MB memory, 0.5 CPU (50000/100000)
//   - medium: 1GB memory, 1.0 CPU (100000/100000)
//   - large:  2GB memory, 2.0 CPU (200000/100000)
//   - xlarge: 4GB memory, 4.0 CPU (400000/100000)
//
// Unknown tiers default to nano limits.
func (t ResourceTier) ToLimits() ResourceLimits {
	const (
		mb        = 1024 * 1024
		cpuPeriod = 100000 // 100ms in microseconds
	)

	switch t {
	case TierNano:
		return ResourceLimits{
			MemoryLimit: 256 * mb,
			CPUQuota:    25000,
			CPUPeriod:   cpuPeriod,
		}
	case TierSmall:
		return ResourceLimits{
			MemoryLimit: 512 * mb,
			CPUQuota:    50000,
			CPUPeriod:   cpuPeriod,
		}
	case TierMedium:
		return ResourceLimits{
			MemoryLimit: 1024 * mb,
			CPUQuota:    100000,
			CPUPeriod:   cpuPeriod,
		}
	case TierLarge:
		return ResourceLimits{
			MemoryLimit: 2048 * mb,
			CPUQuota:    200000,
			CPUPeriod:   cpuPeriod,
		}
	case TierXLarge:
		return ResourceLimits{
			MemoryLimit: 4096 * mb,
			CPUQuota:    400000,
			CPUPeriod:   cpuPeriod,
		}
	default:
		// Default to nano for unknown tiers
		return ResourceLimits{
			MemoryLimit: 256 * mb,
			CPUQuota:    25000,
			CPUPeriod:   cpuPeriod,
		}
	}
}

// ValidTiers returns all valid resource tier values.
func ValidTiers() []ResourceTier {
	return []ResourceTier{TierNano, TierSmall, TierMedium, TierLarge, TierXLarge}
}

// IsValid checks if the ResourceTier is a valid tier value.
func (t ResourceTier) IsValid() bool {
	switch t {
	case TierNano, TierSmall, TierMedium, TierLarge, TierXLarge:
		return true
	default:
		return false
	}
}
