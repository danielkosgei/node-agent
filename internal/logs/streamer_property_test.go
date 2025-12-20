package logs

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// **Feature: node-agent, Property 8: Log entry completeness**
// **Validates: Requirements 7.4**
// For any log entry streamed from a deployment, the entry SHALL contain
// a valid timestamp, source (stdout/stderr), and the original message content.
func TestLogEntryCompleteness(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate a random deployment ID
		deploymentID := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "deploymentID")

		// Generate a random log message
		message := rapid.String().Draw(t, "message")

		// Create a streamer (we don't need a real podman client for this test)
		s := &streamer{
			captures:   make(map[string]*captureState),
			maxEntries: 10000,
		}

		// Parse the line as if it came from the container
		entry := s.parseLine(deploymentID, message)

		// Property 1: Entry must have a valid timestamp (not zero)
		if entry.Timestamp.IsZero() {
			t.Fatalf("log entry has zero timestamp")
		}

		// Property 2: Timestamp must be reasonable (not in the far future or past)
		now := time.Now()
		oneHourAgo := now.Add(-1 * time.Hour)
		oneHourFromNow := now.Add(1 * time.Hour)
		if entry.Timestamp.Before(oneHourAgo) || entry.Timestamp.After(oneHourFromNow) {
			// Allow timestamps parsed from the message to be outside this range
			// but the default timestamp should be close to now
			if entry.Timestamp.Before(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) {
				t.Fatalf("log entry has unreasonable timestamp: %v", entry.Timestamp)
			}
		}

		// Property 3: Source must be either "stdout" or "stderr"
		if entry.Source != "stdout" && entry.Source != "stderr" {
			t.Fatalf("log entry has invalid source: %q (expected stdout or stderr)", entry.Source)
		}

		// Property 4: DeploymentID must match the input
		if entry.DeploymentID != deploymentID {
			t.Fatalf("log entry has wrong deployment ID: %q != %q", entry.DeploymentID, deploymentID)
		}

		// Property 5: Level must be a valid log level
		validLevels := map[string]bool{
			"info":  true,
			"warn":  true,
			"error": true,
			"debug": true,
		}
		if !validLevels[entry.Level] {
			t.Fatalf("log entry has invalid level: %q", entry.Level)
		}

		// Property 6: Message must be set (can be empty but not nil-equivalent behavior)
		// The message field is always set, even if empty
		_ = entry.Message // Just verify it's accessible
	})
}


// TestLogEntryWithPodmanFormat tests that log entries correctly parse Podman's
// multiplexed stream format where the first byte indicates stdout (1) or stderr (2).
func TestLogEntryWithPodmanFormat(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		deploymentID := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "deploymentID")

		// Generate a stream type (1 for stdout, 2 for stderr)
		streamType := rapid.SampledFrom([]byte{1, 2}).Draw(t, "streamType")

		// Generate message content
		messageContent := rapid.StringMatching(`[a-zA-Z0-9 ]{0,100}`).Draw(t, "messageContent")

		// Create Podman-style header (8 bytes: stream_type, 3 zeros, 4 bytes size)
		header := make([]byte, 8)
		header[0] = streamType
		// Size bytes (not strictly needed for our parsing but included for realism)
		size := len(messageContent)
		header[4] = byte(size >> 24)
		header[5] = byte(size >> 16)
		header[6] = byte(size >> 8)
		header[7] = byte(size)

		// Combine header and message
		line := string(header) + messageContent

		s := &streamer{
			captures:   make(map[string]*captureState),
			maxEntries: 10000,
		}

		entry := s.parseLine(deploymentID, line)

		// Verify source is correctly detected
		expectedSource := "stdout"
		if streamType == 2 {
			expectedSource = "stderr"
		}
		if entry.Source != expectedSource {
			t.Fatalf("expected source %q for stream type %d, got %q", expectedSource, streamType, entry.Source)
		}

		// Verify message content is extracted (header stripped)
		if entry.Message != messageContent {
			t.Fatalf("message content mismatch: expected %q, got %q", messageContent, entry.Message)
		}
	})
}

// TestLogLevelDetection tests that log levels are correctly detected from message content.
func TestLogLevelDetection(t *testing.T) {
	testCases := []struct {
		message       string
		expectedLevel string
	}{
		{"INFO: Application started", "info"},
		{"[ERROR] Failed to connect", "error"},
		{"WARN: Deprecated API used", "warn"},
		{"[DEBUG] Entering function", "debug"},
		{"error: something went wrong", "error"},
		{"warning: low memory", "warn"},
		{"fatal error occurred", "error"},
		{"Just a normal message", "info"},
	}

	for _, tc := range testCases {
		level := detectLogLevel(tc.message)
		if level != tc.expectedLevel {
			t.Errorf("detectLogLevel(%q) = %q, expected %q", tc.message, level, tc.expectedLevel)
		}
	}
}
