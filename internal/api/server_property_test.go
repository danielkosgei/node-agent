package api

import (
	"testing"

	pb "github.com/narvanalabs/node-agent/api/proto"
	"pgregory.net/rapid"
)

// **Feature: node-agent, Property 2: Deploy request validation**
// **Validates: Requirements 2.2**
// For any Deploy request received by the Node_Agent, valid requests (with non-empty
// deployment_id, valid artifact, and valid build_type) SHALL be accepted and initiate
// deployment, while invalid requests SHALL be rejected with an appropriate error.
func TestDeployRequestValidation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate a deploy request with varying validity
		req := generateDeployRequest(t)

		// Validate the request
		err := ValidateDeployRequest(req)

		// Determine expected validity
		isValid := isValidDeployRequest(req)

		// Verify validation result matches expected validity
		if isValid && err != nil {
			t.Fatalf("valid request rejected: deployment_id=%q, artifact=%q, build_type=%q, error=%v",
				req.GetDeploymentId(), req.GetArtifact(), req.GetBuildType(), err)
		}
		if !isValid && err == nil {
			t.Fatalf("invalid request accepted: deployment_id=%q, artifact=%q, build_type=%q",
				req.GetDeploymentId(), req.GetArtifact(), req.GetBuildType())
		}

		// Verify specific error types for invalid requests
		if !isValid && err != nil {
			if req == nil || req.DeploymentId == "" {
				if err != ErrEmptyDeploymentID {
					t.Fatalf("expected ErrEmptyDeploymentID, got %v", err)
				}
			} else if req.Artifact == "" {
				if err != ErrEmptyArtifact {
					t.Fatalf("expected ErrEmptyArtifact, got %v", err)
				}
			} else if req.BuildType != "oci" && req.BuildType != "pure-nix" {
				if err != ErrInvalidBuildType {
					t.Fatalf("expected ErrInvalidBuildType, got %v", err)
				}
			}
		}
	})
}


// generateDeployRequest generates a deploy request with varying validity for testing.
func generateDeployRequest(t *rapid.T) *pb.DeployRequest {
	// Decide if we should generate a nil request
	if rapid.IntRange(0, 20).Draw(t, "nilChance") == 0 {
		return nil
	}

	// Generate deployment_id (may be empty for invalid cases)
	var deploymentID string
	if rapid.IntRange(0, 10).Draw(t, "emptyDeploymentIDChance") == 0 {
		deploymentID = ""
	} else {
		deploymentID = rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "deploymentID")
	}

	// Generate artifact (may be empty for invalid cases)
	var artifact string
	if rapid.IntRange(0, 10).Draw(t, "emptyArtifactChance") == 0 {
		artifact = ""
	} else {
		artifact = rapid.StringMatching(`[a-z0-9./-]{5,100}`).Draw(t, "artifact")
	}

	// Generate build_type (may be invalid for testing)
	var buildType string
	buildTypeChoice := rapid.IntRange(0, 10).Draw(t, "buildTypeChoice")
	switch {
	case buildTypeChoice < 4:
		buildType = "oci"
	case buildTypeChoice < 8:
		buildType = "pure-nix"
	case buildTypeChoice == 8:
		buildType = "" // Empty build type
	default:
		// Invalid build type
		buildType = rapid.StringMatching(`[a-z]{3,10}`).Draw(t, "invalidBuildType")
		// Make sure it's not accidentally valid
		if buildType == "oci" || buildType == "pure-nix" {
			buildType = "invalid"
		}
	}

	// Generate optional runtime config
	var config *pb.RuntimeConfig
	if rapid.Bool().Draw(t, "hasConfig") {
		config = generateRuntimeConfig(t)
	}

	// Generate optional secrets
	var secrets map[string]string
	if rapid.Bool().Draw(t, "hasSecrets") {
		secrets = make(map[string]string)
		numSecrets := rapid.IntRange(0, 3).Draw(t, "numSecrets")
		for i := 0; i < numSecrets; i++ {
			key := rapid.StringMatching(`[A-Z][A-Z0-9_]{0,19}`).Draw(t, "secretKey")
			value := rapid.String().Draw(t, "secretValue")
			secrets[key] = value
		}
	}

	return &pb.DeployRequest{
		DeploymentId: deploymentID,
		Artifact:     artifact,
		BuildType:    buildType,
		Config:       config,
		Secrets:      secrets,
	}
}


// generateRuntimeConfig generates a runtime config for testing.
func generateRuntimeConfig(t *rapid.T) *pb.RuntimeConfig {
	tiers := []string{"nano", "small", "medium", "large", "xlarge"}
	tierIdx := rapid.IntRange(0, len(tiers)-1).Draw(t, "tierIndex")

	// Generate env vars
	envVars := make(map[string]string)
	numEnvVars := rapid.IntRange(0, 3).Draw(t, "numEnvVars")
	for i := 0; i < numEnvVars; i++ {
		key := rapid.StringMatching(`[A-Z][A-Z0-9_]{0,19}`).Draw(t, "envKey")
		value := rapid.String().Draw(t, "envValue")
		envVars[key] = value
	}

	// Generate ports
	numPorts := rapid.IntRange(0, 2).Draw(t, "numPorts")
	ports := make([]*pb.PortMapping, numPorts)
	for i := 0; i < numPorts; i++ {
		ports[i] = &pb.PortMapping{
			ContainerPort: int32(rapid.IntRange(1, 65535).Draw(t, "containerPort")),
			Protocol:      rapid.SampledFrom([]string{"tcp", "udp", ""}).Draw(t, "protocol"),
		}
	}

	// Generate optional health check
	var healthCheck *pb.HealthCheckConfig
	if rapid.Bool().Draw(t, "hasHealthCheck") {
		healthCheck = &pb.HealthCheckConfig{
			Path:            "/" + rapid.StringMatching(`[a-z]{0,10}`).Draw(t, "healthPath"),
			Port:            int32(rapid.IntRange(1, 65535).Draw(t, "healthPort")),
			IntervalSeconds: int32(rapid.IntRange(1, 300).Draw(t, "interval")),
			TimeoutSeconds:  int32(rapid.IntRange(1, 60).Draw(t, "timeout")),
			Retries:         int32(rapid.IntRange(1, 10).Draw(t, "retries")),
		}
	}

	return &pb.RuntimeConfig{
		ResourceTier: tiers[tierIdx],
		EnvVars:      envVars,
		Ports:        ports,
		HealthCheck:  healthCheck,
	}
}

// isValidDeployRequest determines if a deploy request is valid according to requirements.
func isValidDeployRequest(req *pb.DeployRequest) bool {
	if req == nil {
		return false
	}
	if req.DeploymentId == "" {
		return false
	}
	if req.Artifact == "" {
		return false
	}
	if req.BuildType != "oci" && req.BuildType != "pure-nix" {
		return false
	}
	return true
}
