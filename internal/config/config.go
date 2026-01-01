package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config holds all configuration for the node agent.
type Config struct {
	NodeID                   string        `json:"node_id"`
	Hostname                 string        `json:"hostname"`
	GRPCPort                 int           `json:"grpc_port"`
	ControlPlaneAddr         string        `json:"control_plane_addr"`
	AtticURL                 string        `json:"attic_url"`
	AtticToken               string        `json:"attic_token"`
	OCIRegistryURL           string        `json:"oci_registry_url"`
	PodmanSocket             string        `json:"podman_socket"`
	StateDir                 string        `json:"state_dir"`
	HeartbeatInterval        time.Duration `json:"heartbeat_interval"`
	ShutdownTimeout          time.Duration `json:"shutdown_timeout"`
	MaxRestarts              int           `json:"max_restarts"`
	MaxConcurrentDeployments int           `json:"max_concurrent_deployments"`
	// AgePrivateKey is the age private key for decrypting SOPS-encrypted secrets.
	// Format: AGE-SECRET-KEY-1... (Bech32 encoded)
	// This key must correspond to the public key used by the control plane for encryption.
	AgePrivateKey string `json:"age_private_key"`
}

// ValidationError represents a configuration validation error.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("config validation error: %s: %s", e.Field, e.Message)
}

// ConfigLoader loads configuration from environment variables and/or files.
type ConfigLoader struct{}

// NewConfigLoader creates a new ConfigLoader.
func NewConfigLoader() *ConfigLoader {
	return &ConfigLoader{}
}

// Load loads configuration from environment variables and optionally a config file.
// Environment variables take precedence over file values.
func (l *ConfigLoader) Load() (*Config, error) {
	cfg := l.defaults()

	// Load from config file if specified
	configFile := os.Getenv("AGENT_CONFIG_FILE")
	if configFile != "" {
		if err := l.loadFromFile(configFile, cfg); err != nil {
			return nil, fmt.Errorf("failed to load config file: %w", err)
		}
	}

	// Override with environment variables
	l.loadFromEnv(cfg)

	return cfg, nil
}

// defaults returns a Config with default values.
func (l *ConfigLoader) defaults() *Config {
	hostname, _ := os.Hostname()
	uid := os.Getuid()

	return &Config{
		NodeID:                   "",
		Hostname:                 hostname,
		GRPCPort:                 9090,
		ControlPlaneAddr:         "",
		AtticURL:                 "",
		OCIRegistryURL:           "",
		PodmanSocket:             fmt.Sprintf("/run/user/%d/podman/podman.sock", uid),
		StateDir:                 "/var/lib/narvana-agent",
		HeartbeatInterval:        10 * time.Second,
		ShutdownTimeout:          30 * time.Second,
		MaxRestarts:              3,
		MaxConcurrentDeployments: 10,
	}
}

// loadFromFile loads configuration from a JSON file.
func (l *ConfigLoader) loadFromFile(path string, cfg *Config) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	// Use a temporary struct for JSON unmarshaling with duration as strings
	type jsonConfig struct {
		NodeID                   string `json:"node_id"`
		Hostname                 string `json:"hostname"`
		GRPCPort                 int    `json:"grpc_port"`
		ControlPlaneAddr         string `json:"control_plane_addr"`
		AtticURL                 string `json:"attic_url"`
		AtticToken               string `json:"attic_token"`
		OCIRegistryURL           string `json:"oci_registry_url"`
		PodmanSocket             string `json:"podman_socket"`
		StateDir                 string `json:"state_dir"`
		HeartbeatInterval        string `json:"heartbeat_interval"`
		ShutdownTimeout          string `json:"shutdown_timeout"`
		MaxRestarts              int    `json:"max_restarts"`
		MaxConcurrentDeployments int    `json:"max_concurrent_deployments"`
		AgePrivateKey            string `json:"age_private_key"`
	}

	var jc jsonConfig
	if err := json.Unmarshal(data, &jc); err != nil {
		return err
	}

	// Apply non-empty values
	if jc.NodeID != "" {
		cfg.NodeID = jc.NodeID
	}
	if jc.Hostname != "" {
		cfg.Hostname = jc.Hostname
	}
	if jc.GRPCPort != 0 {
		cfg.GRPCPort = jc.GRPCPort
	}
	if jc.ControlPlaneAddr != "" {
		cfg.ControlPlaneAddr = jc.ControlPlaneAddr
	}
	if jc.AtticURL != "" {
		cfg.AtticURL = jc.AtticURL
	}
	if jc.AtticToken != "" {
		cfg.AtticToken = jc.AtticToken
	}
	if jc.OCIRegistryURL != "" {
		cfg.OCIRegistryURL = jc.OCIRegistryURL
	}
	if jc.PodmanSocket != "" {
		cfg.PodmanSocket = jc.PodmanSocket
	}
	if jc.StateDir != "" {
		cfg.StateDir = jc.StateDir
	}
	if jc.HeartbeatInterval != "" {
		d, err := time.ParseDuration(jc.HeartbeatInterval)
		if err != nil {
			return fmt.Errorf("invalid heartbeat_interval: %w", err)
		}
		cfg.HeartbeatInterval = d
	}
	if jc.ShutdownTimeout != "" {
		d, err := time.ParseDuration(jc.ShutdownTimeout)
		if err != nil {
			return fmt.Errorf("invalid shutdown_timeout: %w", err)
		}
		cfg.ShutdownTimeout = d
	}
	if jc.MaxRestarts != 0 {
		cfg.MaxRestarts = jc.MaxRestarts
	}
	if jc.MaxConcurrentDeployments != 0 {
		cfg.MaxConcurrentDeployments = jc.MaxConcurrentDeployments
	}
	if jc.AgePrivateKey != "" {
		cfg.AgePrivateKey = jc.AgePrivateKey
	}

	return nil
}

// loadFromEnv loads configuration from environment variables.
func (l *ConfigLoader) loadFromEnv(cfg *Config) {
	if v := os.Getenv("AGENT_NODE_ID"); v != "" {
		cfg.NodeID = v
	}
	if v := os.Getenv("AGENT_HOSTNAME"); v != "" {
		cfg.Hostname = v
	}
	if v := os.Getenv("AGENT_GRPC_PORT"); v != "" {
		if port, err := strconv.Atoi(v); err == nil {
			cfg.GRPCPort = port
		}
	}
	if v := os.Getenv("AGENT_CONTROL_PLANE_ADDR"); v != "" {
		cfg.ControlPlaneAddr = normalizeURL(v)
	}
	if v := os.Getenv("AGENT_ATTIC_URL"); v != "" {
		cfg.AtticURL = v
	}
	if v := os.Getenv("AGENT_ATTIC_TOKEN"); v != "" {
		cfg.AtticToken = v
	}
	if v := os.Getenv("AGENT_OCI_REGISTRY_URL"); v != "" {
		cfg.OCIRegistryURL = v
	}
	if v := os.Getenv("AGENT_PODMAN_SOCKET"); v != "" {
		cfg.PodmanSocket = v
	}
	if v := os.Getenv("AGENT_STATE_DIR"); v != "" {
		cfg.StateDir = v
	}
	if v := os.Getenv("AGENT_HEARTBEAT_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.HeartbeatInterval = d
		}
	}
	if v := os.Getenv("AGENT_SHUTDOWN_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.ShutdownTimeout = d
		}
	}
	if v := os.Getenv("AGENT_MAX_RESTARTS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.MaxRestarts = n
		}
	}
	if v := os.Getenv("AGENT_MAX_CONCURRENT_DEPLOYMENTS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.MaxConcurrentDeployments = n
		}
	}
	if v := os.Getenv("AGENT_AGE_PRIVATE_KEY"); v != "" {
		cfg.AgePrivateKey = v
	}
}

// normalizeURL ensures the URL has a scheme (defaults to http://).
func normalizeURL(addr string) string {
	if addr == "" {
		return addr
	}
	// If it already has a scheme, return as-is
	if len(addr) >= 7 && addr[:7] == "http://" {
		return addr
	}
	if len(addr) >= 8 && addr[:8] == "https://" {
		return addr
	}
	// Default to http://
	return "http://" + addr
}

// Validate validates the configuration and returns an error if required fields are missing.
func (l *ConfigLoader) Validate(cfg *Config) error {
	var errs []error

	if cfg.ControlPlaneAddr == "" {
		errs = append(errs, &ValidationError{
			Field:   "ControlPlaneAddr",
			Message: "control plane address is required",
		})
	}

	if cfg.GRPCPort <= 0 || cfg.GRPCPort > 65535 {
		errs = append(errs, &ValidationError{
			Field:   "GRPCPort",
			Message: "gRPC port must be between 1 and 65535",
		})
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return nil
}
