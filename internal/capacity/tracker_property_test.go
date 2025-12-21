package capacity

import (
	"testing"

	"pgregory.net/rapid"
)

// **Feature: grpc-node-communication, Property 12: Capacity Reporting**
// **Validates: Requirements 14.5**
// For any heartbeat, the available deployment slots should equal max slots minus active deployments.
func TestCapacityReporting(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random max slots (1-100)
		maxSlots := int32(rapid.IntRange(1, 100).Draw(t, "maxSlots"))

		// Create a tracker with the generated max slots
		tracker := NewTracker(maxSlots).(*tracker)

		// Generate random number of reservations (0 to maxSlots)
		numReservations := rapid.IntRange(0, int(maxSlots)).Draw(t, "numReservations")

		// Reserve slots
		for i := 0; i < numReservations; i++ {
			err := tracker.Reserve()
			if err != nil {
				t.Fatalf("unexpected error reserving slot %d: %v", i, err)
			}
		}

		// Verify the property: available_slots = max_slots - active_deployments
		activeDeployments := tracker.ActiveDeployments()
		availableSlots := tracker.AvailableSlots()
		expectedAvailable := maxSlots - activeDeployments

		if availableSlots != expectedAvailable {
			t.Fatalf("capacity reporting property violated: available_slots=%d, expected=%d (max=%d, active=%d)",
				availableSlots, expectedAvailable, maxSlots, activeDeployments)
		}

		// Also verify that active deployments equals the number of reservations
		if activeDeployments != int32(numReservations) {
			t.Fatalf("active deployments mismatch: got %d, expected %d",
				activeDeployments, numReservations)
		}
	})
}

// TestCapacityReportingAfterReleases tests that capacity reporting is correct after releases.
func TestCapacityReportingAfterReleases(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random max slots (1-100)
		maxSlots := int32(rapid.IntRange(1, 100).Draw(t, "maxSlots"))

		// Create a tracker with the generated max slots
		tracker := NewTracker(maxSlots).(*tracker)

		// Generate random number of reservations (0 to maxSlots)
		numReservations := rapid.IntRange(0, int(maxSlots)).Draw(t, "numReservations")

		// Reserve slots
		for i := 0; i < numReservations; i++ {
			_ = tracker.Reserve()
		}

		// Generate random number of releases (0 to numReservations)
		numReleases := rapid.IntRange(0, numReservations).Draw(t, "numReleases")

		// Release slots
		for i := 0; i < numReleases; i++ {
			tracker.Release()
		}

		// Verify the property: available_slots = max_slots - active_deployments
		activeDeployments := tracker.ActiveDeployments()
		availableSlots := tracker.AvailableSlots()
		expectedAvailable := maxSlots - activeDeployments

		if availableSlots != expectedAvailable {
			t.Fatalf("capacity reporting property violated after releases: available_slots=%d, expected=%d (max=%d, active=%d)",
				availableSlots, expectedAvailable, maxSlots, activeDeployments)
		}

		// Verify active deployments is correct
		expectedActive := int32(numReservations - numReleases)
		if activeDeployments != expectedActive {
			t.Fatalf("active deployments mismatch after releases: got %d, expected %d",
				activeDeployments, expectedActive)
		}
	})
}

// TestCapacityReportingInvariant tests that the capacity invariant holds through any sequence of operations.
func TestCapacityReportingInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random max slots (1-50)
		maxSlots := int32(rapid.IntRange(1, 50).Draw(t, "maxSlots"))

		// Create a tracker with the generated max slots
		tracker := NewTracker(maxSlots).(*tracker)

		// Generate a sequence of operations
		numOps := rapid.IntRange(0, 100).Draw(t, "numOps")

		for i := 0; i < numOps; i++ {
			// Randomly choose reserve (true) or release (false)
			isReserve := rapid.Bool().Draw(t, "isReserve")

			if isReserve {
				// Try to reserve - may fail if at capacity
				_ = tracker.Reserve()
			} else {
				// Release - safe to call even if nothing reserved
				tracker.Release()
			}

			// After each operation, verify the invariant
			activeDeployments := tracker.ActiveDeployments()
			availableSlots := tracker.AvailableSlots()
			expectedAvailable := maxSlots - activeDeployments

			if availableSlots != expectedAvailable {
				t.Fatalf("capacity invariant violated at operation %d: available_slots=%d, expected=%d (max=%d, active=%d)",
					i, availableSlots, expectedAvailable, maxSlots, activeDeployments)
			}

			// Verify bounds
			if activeDeployments < 0 || activeDeployments > maxSlots {
				t.Fatalf("active deployments out of bounds at operation %d: %d (max=%d)",
					i, activeDeployments, maxSlots)
			}

			if availableSlots < 0 || availableSlots > maxSlots {
				t.Fatalf("available slots out of bounds at operation %d: %d (max=%d)",
					i, availableSlots, maxSlots)
			}
		}
	})
}


// **Feature: grpc-node-communication, Property 11: Capacity Enforcement**
// **Validates: Requirements 14.3**
// For any node at capacity, new deployment commands should return RESOURCE_EXHAUSTED (ErrCapacityExhausted).
func TestCapacityEnforcement(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random max slots (1-50)
		maxSlots := int32(rapid.IntRange(1, 50).Draw(t, "maxSlots"))

		// Create a tracker with the generated max slots
		tracker := NewTracker(maxSlots)

		// Fill up to capacity
		for i := int32(0); i < maxSlots; i++ {
			err := tracker.Reserve()
			if err != nil {
				t.Fatalf("unexpected error reserving slot %d: %v", i, err)
			}
		}

		// Verify we're at capacity
		if tracker.HasCapacity() {
			t.Fatal("tracker should not have capacity after filling all slots")
		}

		if tracker.AvailableSlots() != 0 {
			t.Fatalf("available slots should be 0 when at capacity, got %d", tracker.AvailableSlots())
		}

		// Try to reserve one more - should fail with ErrCapacityExhausted
		err := tracker.Reserve()
		if err == nil {
			t.Fatal("expected ErrCapacityExhausted when reserving at capacity, got nil")
		}

		if err != ErrCapacityExhausted {
			t.Fatalf("expected ErrCapacityExhausted, got %v", err)
		}

		// Verify state hasn't changed
		if tracker.ActiveDeployments() != maxSlots {
			t.Fatalf("active deployments should still be %d after failed reserve, got %d",
				maxSlots, tracker.ActiveDeployments())
		}
	})
}

// TestCapacityEnforcementAfterRelease tests that capacity is available after release.
func TestCapacityEnforcementAfterRelease(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random max slots (1-50)
		maxSlots := int32(rapid.IntRange(1, 50).Draw(t, "maxSlots"))

		// Create a tracker with the generated max slots
		tracker := NewTracker(maxSlots)

		// Fill up to capacity
		for i := int32(0); i < maxSlots; i++ {
			_ = tracker.Reserve()
		}

		// Verify we're at capacity
		if tracker.HasCapacity() {
			t.Fatal("tracker should not have capacity after filling all slots")
		}

		// Release one slot
		tracker.Release()

		// Verify we now have capacity
		if !tracker.HasCapacity() {
			t.Fatal("tracker should have capacity after releasing a slot")
		}

		if tracker.AvailableSlots() != 1 {
			t.Fatalf("available slots should be 1 after release, got %d", tracker.AvailableSlots())
		}

		// Should be able to reserve again
		err := tracker.Reserve()
		if err != nil {
			t.Fatalf("unexpected error reserving after release: %v", err)
		}

		// Should be at capacity again
		if tracker.HasCapacity() {
			t.Fatal("tracker should not have capacity after re-filling")
		}
	})
}

// TestCapacityEnforcementMultipleAttempts tests that multiple attempts at capacity all fail.
func TestCapacityEnforcementMultipleAttempts(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random max slots (1-20)
		maxSlots := int32(rapid.IntRange(1, 20).Draw(t, "maxSlots"))

		// Create a tracker with the generated max slots
		tracker := NewTracker(maxSlots)

		// Fill up to capacity
		for i := int32(0); i < maxSlots; i++ {
			_ = tracker.Reserve()
		}

		// Generate random number of additional attempts (1-50)
		numAttempts := rapid.IntRange(1, 50).Draw(t, "numAttempts")

		// All attempts should fail with ErrCapacityExhausted
		for i := 0; i < numAttempts; i++ {
			err := tracker.Reserve()
			if err != ErrCapacityExhausted {
				t.Fatalf("attempt %d: expected ErrCapacityExhausted, got %v", i, err)
			}
		}

		// Verify state hasn't changed
		if tracker.ActiveDeployments() != maxSlots {
			t.Fatalf("active deployments should still be %d after %d failed attempts, got %d",
				maxSlots, numAttempts, tracker.ActiveDeployments())
		}
	})
}
