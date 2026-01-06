package models

import (
	"encoding/json"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// **Feature: node-agent, Property 9: Resource tier to limits mapping**
// **Validates: Requirements 8.1, 8.2, 8.3, 8.4, 8.5, 8.6**
func TestResourceTierToLimitsMapping(t *testing.T) {
	// Define expected limits for each tier based on requirements
	expectedLimits := map[ResourceTier]ResourceLimits{
		TierNano: {
			MemoryLimit: 256 * 1024 * 1024,  // 256MB
			CPUQuota:    25000,               // 0.25 CPU
			CPUPeriod:   100000,
		},
		TierSmall: {
			MemoryLimit: 512 * 1024 * 1024,  // 512MB
			CPUQuota:    50000,               // 0.5 CPU
			CPUPeriod:   100000,
		},
		TierMedium: {
			MemoryLimit: 1024 * 1024 * 1024, // 1GB
			CPUQuota:    100000,              // 1.0 CPU
			CPUPeriod:   100000,
		},
		TierLarge: {
			MemoryLimit: 2048 * 1024 * 1024, // 2GB
			CPUQuota:    200000,              // 2.0 CPU
			CPUPeriod:   100000,
		},
		TierXLarge: {
			MemoryLimit: 4096 * 1024 * 1024, // 4GB
			CPUQuota:    400000,              // 4.0 CPU
			CPUPeriod:   100000,
		},
	}

	rapid.Check(t, func(t *rapid.T) {
		// Generate a random valid resource tier
		tiers := ValidTiers()
		tierIdx := rapid.IntRange(0, len(tiers)-1).Draw(t, "tierIndex")
		tier := tiers[tierIdx]

		// Get the limits for this tier
		limits := tier.ToLimits()

		// Verify the limits match the expected values
		expected, ok := expectedLimits[tier]
		if !ok {
			t.Fatalf("unexpected tier: %s", tier)
		}

		if limits.MemoryLimit != expected.MemoryLimit {
			t.Fatalf("tier %s: expected memory %d, got %d", tier, expected.MemoryLimit, limits.MemoryLimit)
		}

		if limits.CPUQuota != expected.CPUQuota {
			t.Fatalf("tier %s: expected CPU quota %d, got %d", tier, expected.CPUQuota, limits.CPUQuota)
		}

		if limits.CPUPeriod != expected.CPUPeriod {
			t.Fatalf("tier %s: expected CPU period %d, got %d", tier, expected.CPUPeriod, limits.CPUPeriod)
		}
	})
}


// **Feature: node-agent, Property 11: Deployment state JSON round-trip**
// **Validates: Requirements 10.4, 10.5**
func TestDeploymentStateJSONRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate a random DeploymentState
		state := generateDeploymentState(t)

		// Serialize to JSON
		data, err := json.Marshal(state)
		if err != nil {
			t.Fatalf("failed to marshal DeploymentState: %v", err)
		}

		// Deserialize back
		var restored DeploymentState
		err = json.Unmarshal(data, &restored)
		if err != nil {
			t.Fatalf("failed to unmarshal DeploymentState: %v", err)
		}

		// Verify all fields are preserved
		if state.DeploymentID != restored.DeploymentID {
			t.Fatalf("DeploymentID mismatch: %q != %q", state.DeploymentID, restored.DeploymentID)
		}
		if state.ContainerID != restored.ContainerID {
			t.Fatalf("ContainerID mismatch: %q != %q", state.ContainerID, restored.ContainerID)
		}
		if state.Artifact != restored.Artifact {
			t.Fatalf("Artifact mismatch: %q != %q", state.Artifact, restored.Artifact)
		}
		if state.BuildType != restored.BuildType {
			t.Fatalf("BuildType mismatch: %q != %q", state.BuildType, restored.BuildType)
		}
		if state.Status != restored.Status {
			t.Fatalf("Status mismatch: %q != %q", state.Status, restored.Status)
		}
		if state.RestartCount != restored.RestartCount {
			t.Fatalf("RestartCount mismatch: %d != %d", state.RestartCount, restored.RestartCount)
		}
		if state.Config.ResourceTier != restored.Config.ResourceTier {
			t.Fatalf("ResourceTier mismatch: %q != %q", state.Config.ResourceTier, restored.Config.ResourceTier)
		}
		// Compare timestamps (JSON loses nanosecond precision, so compare Unix seconds)
		if state.CreatedAt.Unix() != restored.CreatedAt.Unix() {
			t.Fatalf("CreatedAt mismatch: %v != %v", state.CreatedAt, restored.CreatedAt)
		}
		if state.UpdatedAt.Unix() != restored.UpdatedAt.Unix() {
			t.Fatalf("UpdatedAt mismatch: %v != %v", state.UpdatedAt, restored.UpdatedAt)
		}
		// Verify CrashInfo is preserved
		if (state.CrashInfo == nil) != (restored.CrashInfo == nil) {
			t.Fatalf("CrashInfo nil mismatch: original=%v, restored=%v", state.CrashInfo == nil, restored.CrashInfo == nil)
		}
		if state.CrashInfo != nil {
			if state.CrashInfo.ExitCode != restored.CrashInfo.ExitCode {
				t.Fatalf("CrashInfo.ExitCode mismatch: %d != %d", state.CrashInfo.ExitCode, restored.CrashInfo.ExitCode)
			}
			if state.CrashInfo.Signal != restored.CrashInfo.Signal {
				t.Fatalf("CrashInfo.Signal mismatch: %q != %q", state.CrashInfo.Signal, restored.CrashInfo.Signal)
			}
			if state.CrashInfo.ExitType != restored.CrashInfo.ExitType {
				t.Fatalf("CrashInfo.ExitType mismatch: %q != %q", state.CrashInfo.ExitType, restored.CrashInfo.ExitType)
			}
			if state.CrashInfo.LastOutput != restored.CrashInfo.LastOutput {
				t.Fatalf("CrashInfo.LastOutput mismatch")
			}
			if state.CrashInfo.CapturedAt.Unix() != restored.CrashInfo.CapturedAt.Unix() {
				t.Fatalf("CrashInfo.CapturedAt mismatch: %v != %v", state.CrashInfo.CapturedAt, restored.CrashInfo.CapturedAt)
			}
		}
	})
}

// **Feature: deployment-crash-diagnostics, Property: CrashInfo round-trip**
// For any valid CrashInfo, serializing to JSON and deserializing should produce
// an equivalent CrashInfo.
// **Validates: Requirements 2.3**
func TestCrashInfoJSONRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate a random CrashInfo
		crashInfo := generateCrashInfo(t)

		// Serialize to JSON
		data, err := json.Marshal(crashInfo)
		if err != nil {
			t.Fatalf("failed to marshal CrashInfo: %v", err)
		}

		// Deserialize back
		var restored CrashInfo
		err = json.Unmarshal(data, &restored)
		if err != nil {
			t.Fatalf("failed to unmarshal CrashInfo: %v", err)
		}

		// Verify all fields are preserved
		if crashInfo.ExitCode != restored.ExitCode {
			t.Fatalf("ExitCode mismatch: %d != %d", crashInfo.ExitCode, restored.ExitCode)
		}
		if crashInfo.Signal != restored.Signal {
			t.Fatalf("Signal mismatch: %q != %q", crashInfo.Signal, restored.Signal)
		}
		if crashInfo.ExitType != restored.ExitType {
			t.Fatalf("ExitType mismatch: %q != %q", crashInfo.ExitType, restored.ExitType)
		}
		if crashInfo.LastOutput != restored.LastOutput {
			t.Fatalf("LastOutput mismatch: %q != %q", crashInfo.LastOutput, restored.LastOutput)
		}
		// Compare timestamps (JSON loses nanosecond precision, so compare Unix seconds)
		if crashInfo.CapturedAt.Unix() != restored.CapturedAt.Unix() {
			t.Fatalf("CapturedAt mismatch: %v != %v", crashInfo.CapturedAt, restored.CapturedAt)
		}
	})
}

// generateCrashInfo creates a random CrashInfo for testing.
func generateCrashInfo(t *rapid.T) CrashInfo {
	exitTypes := []string{"crash", "clean_exit", "signal"}
	exitTypeIdx := rapid.IntRange(0, len(exitTypes)-1).Draw(t, "exitTypeIndex")
	exitType := exitTypes[exitTypeIdx]

	// Generate exit code based on exit type
	var exitCode int
	var signal string
	switch exitType {
	case "clean_exit":
		exitCode = 0
	case "crash":
		exitCode = rapid.IntRange(1, 128).Draw(t, "exitCode")
	case "signal":
		// Signal exit codes are 128 + signal number
		signals := []struct {
			code int
			name string
		}{
			{137, "SIGKILL"},
			{143, "SIGTERM"},
			{139, "SIGSEGV"},
			{134, "SIGABRT"},
			{136, "SIGFPE"},
		}
		sigIdx := rapid.IntRange(0, len(signals)-1).Draw(t, "signalIndex")
		exitCode = signals[sigIdx].code
		signal = signals[sigIdx].name
	}

	// Generate last output (0-100 lines of random text)
	numLines := rapid.IntRange(0, 100).Draw(t, "numOutputLines")
	var lastOutput string
	for i := 0; i < numLines; i++ {
		line := rapid.StringMatching(`[a-zA-Z0-9 ]{0,80}`).Draw(t, "outputLine")
		if i > 0 {
			lastOutput += "\n"
		}
		lastOutput += line
	}

	return CrashInfo{
		ExitCode:   exitCode,
		Signal:     signal,
		ExitType:   exitType,
		LastOutput: lastOutput,
		CapturedAt: time.Unix(rapid.Int64Range(0, 2000000000).Draw(t, "capturedAt"), 0),
	}
}

// generateDeploymentState creates a random DeploymentState for testing.
func generateDeploymentState(t *rapid.T) DeploymentState {
	tiers := ValidTiers()
	tierIdx := rapid.IntRange(0, len(tiers)-1).Draw(t, "tierIndex")

	buildTypes := []BuildType{BuildTypeOCI, BuildTypePureNix}
	buildTypeIdx := rapid.IntRange(0, len(buildTypes)-1).Draw(t, "buildTypeIndex")

	statuses := []Status{StatusPending, StatusStarting, StatusRunning, StatusStopping, StatusStopped, StatusFailed}
	statusIdx := rapid.IntRange(0, len(statuses)-1).Draw(t, "statusIndex")

	// Generate env vars
	envVars := make(map[string]string)
	numEnvVars := rapid.IntRange(0, 5).Draw(t, "numEnvVars")
	for i := 0; i < numEnvVars; i++ {
		key := rapid.StringMatching(`[A-Z][A-Z0-9_]{0,19}`).Draw(t, "envKey")
		value := rapid.String().Draw(t, "envValue")
		envVars[key] = value
	}

	// Generate ports
	numPorts := rapid.IntRange(0, 3).Draw(t, "numPorts")
	ports := make([]PortMapping, numPorts)
	for i := 0; i < numPorts; i++ {
		ports[i] = PortMapping{
			ContainerPort: rapid.IntRange(1, 65535).Draw(t, "containerPort"),
			Protocol:      rapid.SampledFrom([]string{"tcp", "udp", ""}).Draw(t, "protocol"),
		}
	}

	// Generate optional health check
	var healthCheck *HealthCheckConfig
	if rapid.Bool().Draw(t, "hasHealthCheck") {
		healthCheck = &HealthCheckConfig{
			Path:            "/" + rapid.StringMatching(`[a-z]{0,10}`).Draw(t, "healthPath"),
			Port:            rapid.IntRange(1, 65535).Draw(t, "healthPort"),
			IntervalSeconds: rapid.IntRange(1, 300).Draw(t, "interval"),
			TimeoutSeconds:  rapid.IntRange(1, 60).Draw(t, "timeout"),
			Retries:         rapid.IntRange(1, 10).Draw(t, "retries"),
		}
	}

	return DeploymentState{
		DeploymentID: rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "deploymentID"),
		ContainerID:  rapid.StringMatching(`[a-f0-9]{12,64}`).Draw(t, "containerID"),
		Artifact:     rapid.StringMatching(`[a-z0-9./-]{5,100}`).Draw(t, "artifact"),
		BuildType:    buildTypes[buildTypeIdx],
		Config: RuntimeConfig{
			ResourceTier: tiers[tierIdx],
			EnvVars:      envVars,
			Ports:        ports,
			HealthCheck:  healthCheck,
		},
		Status:       statuses[statusIdx],
		RestartCount: rapid.IntRange(0, 10).Draw(t, "restartCount"),
		CreatedAt:    time.Unix(rapid.Int64Range(0, 2000000000).Draw(t, "createdAt"), 0),
		UpdatedAt:    time.Unix(rapid.Int64Range(0, 2000000000).Draw(t, "updatedAt"), 0),
		CrashInfo:    generateOptionalCrashInfo(t),
	}
}

// generateOptionalCrashInfo creates an optional CrashInfo for testing.
func generateOptionalCrashInfo(t *rapid.T) *CrashInfo {
	if !rapid.Bool().Draw(t, "hasCrashInfo") {
		return nil
	}
	crashInfo := generateCrashInfo(t)
	return &crashInfo
}
