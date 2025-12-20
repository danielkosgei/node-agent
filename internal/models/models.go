// Package models defines the core data types for the node agent.
package models

import (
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
	Artifact     string            `json:"artifact"`
	BuildType    BuildType         `json:"build_type"`
	Config       RuntimeConfig     `json:"config"`
	Secrets      map[string]string `json:"secrets,omitempty"`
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
