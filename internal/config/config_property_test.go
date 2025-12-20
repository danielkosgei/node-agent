package config

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// **Feature: node-agent, Property 13: Configuration validation**
// *For any* configuration, missing required fields (ControlPlaneAddr, GRPCPort)
// SHALL cause validation to fail with a clear error, while valid configurations
// SHALL pass validation.
// **Validates: Requirements 11.6**
func TestConfigValidation(t *testing.T) {
	loader := NewConfigLoader()

	rapid.Check(t, func(t *rapid.T) {
		// Generate a configuration with random values
		cfg := &Config{
			NodeID:            rapid.String().Draw(t, "node_id"),
			Hostname:          rapid.String().Draw(t, "hostname"),
			GRPCPort:          rapid.IntRange(-100, 70000).Draw(t, "grpc_port"),
			ControlPlaneAddr:  rapid.StringMatching(`^[a-z]*$`).Draw(t, "control_plane_addr"),
			AtticURL:          rapid.String().Draw(t, "attic_url"),
			OCIRegistryURL:    rapid.String().Draw(t, "oci_registry_url"),
			PodmanSocket:      rapid.String().Draw(t, "podman_socket"),
			StateDir:          rapid.String().Draw(t, "state_dir"),
			HeartbeatInterval: time.Duration(rapid.IntRange(1, 60).Draw(t, "heartbeat_interval")) * time.Second,
			ShutdownTimeout:   time.Duration(rapid.IntRange(1, 120).Draw(t, "shutdown_timeout")) * time.Second,
			MaxRestarts:       rapid.IntRange(0, 10).Draw(t, "max_restarts"),
		}

		err := loader.Validate(cfg)

		// Check: if ControlPlaneAddr is empty, validation must fail
		if cfg.ControlPlaneAddr == "" {
			if err == nil {
				t.Fatalf("expected validation to fail when ControlPlaneAddr is empty, but it passed")
			}
		}

		// Check: if GRPCPort is invalid (<=0 or >65535), validation must fail
		if cfg.GRPCPort <= 0 || cfg.GRPCPort > 65535 {
			if err == nil {
				t.Fatalf("expected validation to fail when GRPCPort is %d, but it passed", cfg.GRPCPort)
			}
		}

		// Check: if both required fields are valid, validation must pass
		if cfg.ControlPlaneAddr != "" && cfg.GRPCPort > 0 && cfg.GRPCPort <= 65535 {
			if err != nil {
				t.Fatalf("expected validation to pass with valid config, but got error: %v", err)
			}
		}
	})
}

// Test that valid configurations always pass validation
func TestValidConfigAlwaysPasses(t *testing.T) {
	loader := NewConfigLoader()

	rapid.Check(t, func(t *rapid.T) {
		// Generate a valid configuration
		cfg := &Config{
			NodeID:            rapid.String().Draw(t, "node_id"),
			Hostname:          rapid.String().Draw(t, "hostname"),
			GRPCPort:          rapid.IntRange(1, 65535).Draw(t, "grpc_port"),
			ControlPlaneAddr:  rapid.StringMatching(`^[a-z]+:[0-9]+$`).Draw(t, "control_plane_addr"),
			AtticURL:          rapid.String().Draw(t, "attic_url"),
			OCIRegistryURL:    rapid.String().Draw(t, "oci_registry_url"),
			PodmanSocket:      rapid.String().Draw(t, "podman_socket"),
			StateDir:          rapid.String().Draw(t, "state_dir"),
			HeartbeatInterval: time.Duration(rapid.IntRange(1, 60).Draw(t, "heartbeat_interval")) * time.Second,
			ShutdownTimeout:   time.Duration(rapid.IntRange(1, 120).Draw(t, "shutdown_timeout")) * time.Second,
			MaxRestarts:       rapid.IntRange(0, 10).Draw(t, "max_restarts"),
		}

		err := loader.Validate(cfg)
		if err != nil {
			t.Fatalf("expected valid config to pass validation, but got error: %v", err)
		}
	})
}

// Test that invalid configurations always fail validation
func TestInvalidConfigAlwaysFails(t *testing.T) {
	loader := NewConfigLoader()

	rapid.Check(t, func(t *rapid.T) {
		// Generate an invalid configuration (missing ControlPlaneAddr)
		cfg := &Config{
			NodeID:            rapid.String().Draw(t, "node_id"),
			Hostname:          rapid.String().Draw(t, "hostname"),
			GRPCPort:          rapid.IntRange(1, 65535).Draw(t, "grpc_port"),
			ControlPlaneAddr:  "", // Required field is empty
			AtticURL:          rapid.String().Draw(t, "attic_url"),
			OCIRegistryURL:    rapid.String().Draw(t, "oci_registry_url"),
			PodmanSocket:      rapid.String().Draw(t, "podman_socket"),
			StateDir:          rapid.String().Draw(t, "state_dir"),
			HeartbeatInterval: time.Duration(rapid.IntRange(1, 60).Draw(t, "heartbeat_interval")) * time.Second,
			ShutdownTimeout:   time.Duration(rapid.IntRange(1, 120).Draw(t, "shutdown_timeout")) * time.Second,
			MaxRestarts:       rapid.IntRange(0, 10).Draw(t, "max_restarts"),
		}

		err := loader.Validate(cfg)
		if err == nil {
			t.Fatalf("expected invalid config (empty ControlPlaneAddr) to fail validation, but it passed")
		}
	})
}
