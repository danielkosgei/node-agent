package health

import (
	"testing"

	"github.com/narvanalabs/node-agent/internal/models"
	"pgregory.net/rapid"
)

// **Feature: node-agent, Property 7: Health check status accuracy**
// **Validates: Requirements 6.1, 6.2, 6.3, 6.4**
//
// Property: For any deployment with health checks configured, the health status
// SHALL reflect the actual health check results:
// - healthy after successful checks
// - unhealthy after consecutive failures equal to retry count
// - healthy again after recovery
func TestHealthCheckStatusAccuracy(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Generate health check configuration with valid parameters
		retries := rapid.IntRange(1, 5).Draw(rt, "retries")

		// Create a sequence of health check results (true = success, false = failure)
		numChecks := rapid.IntRange(1, 20).Draw(rt, "numChecks")
		checkResults := make([]bool, numChecks)
		for i := 0; i < numChecks; i++ {
			checkResults[i] = rapid.Bool().Draw(rt, "checkResult")
		}

		// Create health checker
		chk := NewChecker().(*checker)

		config := &models.HealthCheckConfig{
			Path:            "/health",
			Port:            8080, // Dummy port, we won't actually make HTTP calls
			IntervalSeconds: 1,
			TimeoutSeconds:  1,
			Retries:         retries,
		}

		deploymentID := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(rt, "deploymentID")

		// Register deployment (without starting the checker to avoid actual HTTP calls)
		err := chk.RegisterDeployment(deploymentID, config)
		if err != nil {
			rt.Fatalf("failed to register deployment: %v", err)
		}

		// Simulate health checks and verify status transitions
		consecutiveFailures := 0
		expectedStatus := models.HealthStatusUnknown

		for i, success := range checkResults {
			// Get the deployment health state
			dh := chk.deployments[deploymentID]

			// Simulate the check result by directly calling record functions
			if success {
				chk.recordSuccess(deploymentID, dh)
				consecutiveFailures = 0
				expectedStatus = models.HealthStatusHealthy
			} else {
				chk.recordFailure(deploymentID, dh)
				consecutiveFailures++
				if consecutiveFailures >= retries {
					expectedStatus = models.HealthStatusUnhealthy
				}
			}

			// Verify the status matches expected
			actualStatus := chk.GetHealth(deploymentID)
			if actualStatus != expectedStatus {
				rt.Fatalf("check %d: expected status %s, got %s (consecutive failures: %d, retries: %d)",
					i, expectedStatus, actualStatus, consecutiveFailures, retries)
			}
		}
	})
}

// TestHealthCheckRecovery tests that health status transitions correctly from
// unhealthy back to healthy after a successful check.
func TestHealthCheckRecovery(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		retries := rapid.IntRange(1, 5).Draw(rt, "retries")

		chk := NewChecker().(*checker)

		config := &models.HealthCheckConfig{
			Path:            "/health",
			Port:            8080,
			IntervalSeconds: 1,
			TimeoutSeconds:  1,
			Retries:         retries,
		}

		deploymentID := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(rt, "deploymentID")

		err := chk.RegisterDeployment(deploymentID, config)
		if err != nil {
			rt.Fatalf("failed to register deployment: %v", err)
		}

		dh := chk.deployments[deploymentID]

		// First, make it unhealthy by failing 'retries' times
		for i := 0; i < retries; i++ {
			chk.recordFailure(deploymentID, dh)
		}

		// Verify it's unhealthy
		if chk.GetHealth(deploymentID) != models.HealthStatusUnhealthy {
			rt.Fatalf("expected unhealthy status after %d failures", retries)
		}

		// Now recover with a single success
		chk.recordSuccess(deploymentID, dh)

		// Verify it's healthy again (recovery)
		if chk.GetHealth(deploymentID) != models.HealthStatusHealthy {
			rt.Fatalf("expected healthy status after recovery")
		}

		// Verify consecutive failures reset
		if dh.consecutiveFailures != 0 {
			rt.Fatalf("expected consecutive failures to be 0 after recovery, got %d", dh.consecutiveFailures)
		}
	})
}

// TestHealthCheckUnhealthyThreshold tests that the deployment becomes unhealthy
// exactly when consecutive failures reach the retry count.
func TestHealthCheckUnhealthyThreshold(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		retries := rapid.IntRange(1, 10).Draw(rt, "retries")

		chk := NewChecker().(*checker)

		config := &models.HealthCheckConfig{
			Path:            "/health",
			Port:            8080,
			IntervalSeconds: 1,
			TimeoutSeconds:  1,
			Retries:         retries,
		}

		deploymentID := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(rt, "deploymentID")

		err := chk.RegisterDeployment(deploymentID, config)
		if err != nil {
			rt.Fatalf("failed to register deployment: %v", err)
		}

		dh := chk.deployments[deploymentID]

		// Fail (retries - 1) times - should still be unknown
		for i := 0; i < retries-1; i++ {
			chk.recordFailure(deploymentID, dh)
			status := chk.GetHealth(deploymentID)
			if status == models.HealthStatusUnhealthy {
				rt.Fatalf("became unhealthy too early at failure %d (retries=%d)", i+1, retries)
			}
		}

		// One more failure should make it unhealthy
		chk.recordFailure(deploymentID, dh)
		if chk.GetHealth(deploymentID) != models.HealthStatusUnhealthy {
			rt.Fatalf("expected unhealthy after exactly %d failures", retries)
		}
	})
}
