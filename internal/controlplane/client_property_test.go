package controlplane

import (
	"math"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"pgregory.net/rapid"
)

// **Feature: grpc-node-communication, Property 6: Exponential Backoff with Jitter**
// **Validates: Requirements 6.2**
//
// *For any* sequence of retry attempts, the backoff duration should double each time
// (with jitter) up to the maximum.
func TestProperty_ExponentialBackoffWithJitter(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate random but valid configuration
		// Use realistic jitter values (at least 1% to avoid floating point precision issues)
		initialBackoffMs := rapid.Int64Range(100, 5000).Draw(t, "initialBackoffMs")
		maxBackoffMs := rapid.Int64Range(initialBackoffMs*2, 120000).Draw(t, "maxBackoffMs")
		multiplier := rapid.Float64Range(1.5, 3.0).Draw(t, "multiplier")
		jitter := rapid.Float64Range(0.01, 0.5).Draw(t, "jitter") // At least 1% jitter
		attempt := rapid.IntRange(0, 20).Draw(t, "attempt")

		cfg := &Config{
			InitialBackoff:    time.Duration(initialBackoffMs) * time.Millisecond,
			MaxBackoff:        time.Duration(maxBackoffMs) * time.Millisecond,
			BackoffMultiplier: multiplier,
			BackoffJitter:     jitter,
			ControlPlaneAddr:  "localhost:9090",
		}

		client, err := NewClient(cfg, nil, nil)
		if err != nil {
			t.Fatalf("failed to create client: %v", err)
		}

		backoff := client.CalculateBackoff(attempt)

		// Property 1: Backoff should always be positive
		if backoff <= 0 {
			t.Fatalf("backoff should be positive, got %v", backoff)
		}

		// Property 2: Backoff should never exceed maxBackoff * (1 + jitter)
		// Due to jitter, the actual max can be slightly higher
		// Add small epsilon for floating point tolerance
		epsilon := 1.0 // 1 nanosecond tolerance
		maxWithJitter := float64(cfg.MaxBackoff) * (1 + cfg.BackoffJitter) + epsilon
		if float64(backoff) > maxWithJitter {
			t.Fatalf("backoff %v exceeds max with jitter %v", backoff, time.Duration(maxWithJitter))
		}

		// Property 3: Backoff should be at least minBackoff * (1 - jitter) for attempt 0
		// For higher attempts, the base grows exponentially
		if attempt == 0 {
			minWithJitter := float64(cfg.InitialBackoff) * (1 - cfg.BackoffJitter) - epsilon
			if float64(backoff) < minWithJitter {
				t.Fatalf("backoff %v is less than min with jitter %v for attempt 0", backoff, time.Duration(minWithJitter))
			}
		}

		// Property 4: The backoff should be within jitter range of the expected base
		expectedBase := float64(cfg.InitialBackoff) * math.Pow(cfg.BackoffMultiplier, float64(attempt))
		if expectedBase > float64(cfg.MaxBackoff) {
			expectedBase = float64(cfg.MaxBackoff)
		}

		// Add small epsilon for floating point tolerance
		minExpected := expectedBase * (1 - cfg.BackoffJitter) - epsilon
		maxExpected := expectedBase * (1 + cfg.BackoffJitter) + epsilon

		if float64(backoff) < minExpected || float64(backoff) > maxExpected {
			t.Fatalf("backoff %v is outside expected range [%v, %v] for attempt %d",
				backoff, time.Duration(minExpected), time.Duration(maxExpected), attempt)
		}
	})
}

// **Feature: grpc-node-communication, Property 10: Retry Classification**
// **Validates: Requirements 9.1, 9.2**
//
// *For any* gRPC error, UNAVAILABLE and DEADLINE_EXCEEDED should trigger retries,
// while INVALID_ARGUMENT should not.
func TestProperty_RetryClassification(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Test retryable codes
		retryableCodes := []string{"Unavailable", "DeadlineExceeded", "ResourceExhausted"}
		nonRetryableCodes := []string{"InvalidArgument", "NotFound", "AlreadyExists",
			"PermissionDenied", "Unauthenticated", "FailedPrecondition",
			"Aborted", "OutOfRange", "Unimplemented", "Internal", "DataLoss", "Canceled"}

		// Pick a random code type
		isRetryable := rapid.Bool().Draw(t, "isRetryable")

		var code string
		if isRetryable {
			idx := rapid.IntRange(0, len(retryableCodes)-1).Draw(t, "retryableIdx")
			code = retryableCodes[idx]
		} else {
			idx := rapid.IntRange(0, len(nonRetryableCodes)-1).Draw(t, "nonRetryableIdx")
			code = nonRetryableCodes[idx]
		}

		err := createGRPCError(code)
		result := IsRetryable(err)

		if isRetryable && !result {
			t.Fatalf("expected %s to be retryable, but it was not", code)
		}
		if !isRetryable && result {
			t.Fatalf("expected %s to NOT be retryable, but it was", code)
		}
	})
}

// createGRPCError creates a gRPC error with the given code name.
func createGRPCError(codeName string) error {
	var code codes.Code
	switch codeName {
	case "Unavailable":
		code = codes.Unavailable
	case "DeadlineExceeded":
		code = codes.DeadlineExceeded
	case "ResourceExhausted":
		code = codes.ResourceExhausted
	case "InvalidArgument":
		code = codes.InvalidArgument
	case "NotFound":
		code = codes.NotFound
	case "AlreadyExists":
		code = codes.AlreadyExists
	case "PermissionDenied":
		code = codes.PermissionDenied
	case "Unauthenticated":
		code = codes.Unauthenticated
	case "FailedPrecondition":
		code = codes.FailedPrecondition
	case "Aborted":
		code = codes.Aborted
	case "OutOfRange":
		code = codes.OutOfRange
	case "Unimplemented":
		code = codes.Unimplemented
	case "Internal":
		code = codes.Internal
	case "DataLoss":
		code = codes.DataLoss
	case "Canceled":
		code = codes.Canceled
	default:
		code = codes.Unknown
	}

	return status.Error(code, "test error")
}
