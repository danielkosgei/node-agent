// Package logs provides log streaming functionality for deployments.
package logs

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/narvanalabs/node-agent/internal/podman"
)

// LogEntry represents a single log entry from a container.
type LogEntry struct {
	DeploymentID string    `json:"deployment_id"`
	Source       string    `json:"source"` // "stdout" or "stderr"
	Level        string    `json:"level"`  // "info", "warn", "error"
	Message      string    `json:"message"`
	Timestamp    time.Time `json:"timestamp"`
}

// StreamOptions defines options for streaming logs.
type StreamOptions struct {
	Follow    bool
	TailLines int
}

// Streamer defines the interface for log streaming operations.
type Streamer interface {
	// StartCapture begins capturing logs for a deployment.
	StartCapture(deploymentID string, containerID string) error
	// StopCapture stops capturing logs for a deployment.
	StopCapture(deploymentID string) error
	// Stream returns a channel of log entries.
	Stream(ctx context.Context, deploymentID string, opts StreamOptions) (<-chan *LogEntry, error)
	// GetTail returns the last N log entries.
	GetTail(deploymentID string, lines int) ([]*LogEntry, error)
}


// captureState holds the state for a single deployment's log capture.
type captureState struct {
	containerID string
	entries     []*LogEntry
	mu          sync.RWMutex
	cancelFunc  context.CancelFunc
	subscribers []chan *LogEntry
	subMu       sync.RWMutex
}

// streamer implements the Streamer interface.
type streamer struct {
	podmanClient podman.Client
	captures     map[string]*captureState
	mu           sync.RWMutex
	maxEntries   int // Maximum entries to keep in memory per deployment
}

// NewStreamer creates a new log streamer instance.
func NewStreamer(podmanClient podman.Client) Streamer {
	return &streamer{
		podmanClient: podmanClient,
		captures:     make(map[string]*captureState),
		maxEntries:   10000, // Keep last 10k entries per deployment
	}
}

// StartCapture begins capturing logs for a deployment.
func (s *streamer) StartCapture(deploymentID string, containerID string) error {
	if deploymentID == "" {
		return fmt.Errorf("deployment ID cannot be empty")
	}
	if containerID == "" {
		return fmt.Errorf("container ID cannot be empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// If already capturing, stop the existing capture first
	if existing, ok := s.captures[deploymentID]; ok {
		if existing.cancelFunc != nil {
			existing.cancelFunc()
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	state := &captureState{
		containerID: containerID,
		entries:     make([]*LogEntry, 0),
		cancelFunc:  cancel,
		subscribers: make([]chan *LogEntry, 0),
	}
	s.captures[deploymentID] = state

	// Start background log capture
	go s.captureLoop(ctx, deploymentID, state)

	return nil
}


// StopCapture stops capturing logs for a deployment.
func (s *streamer) StopCapture(deploymentID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, ok := s.captures[deploymentID]
	if !ok {
		return nil // Not an error if not capturing
	}

	// Cancel the capture context
	if state.cancelFunc != nil {
		state.cancelFunc()
	}

	// Close all subscriber channels to signal completion
	state.subMu.Lock()
	for _, ch := range state.subscribers {
		close(ch)
	}
	state.subscribers = nil
	state.subMu.Unlock()

	delete(s.captures, deploymentID)
	return nil
}

// captureLoop continuously reads logs from the container and stores them.
func (s *streamer) captureLoop(ctx context.Context, deploymentID string, state *captureState) {
	opts := podman.LogOptions{
		Follow: true,
		Tail:   100, // Start with last 100 lines
	}

	reader, err := s.podmanClient.GetLogs(ctx, state.containerID, opts)
	if err != nil {
		// Log error but don't crash - container might not be ready yet
		return
	}
	defer reader.Close()

	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return
		default:
		}

		line := scanner.Text()
		entry := s.parseLine(deploymentID, line)

		// Store the entry
		state.mu.Lock()
		state.entries = append(state.entries, entry)
		// Trim if exceeding max entries
		if len(state.entries) > s.maxEntries {
			state.entries = state.entries[len(state.entries)-s.maxEntries:]
		}
		state.mu.Unlock()

		// Notify subscribers
		state.subMu.RLock()
		for _, ch := range state.subscribers {
			select {
			case ch <- entry:
			default:
				// Skip if subscriber is slow
			}
		}
		state.subMu.RUnlock()
	}
}


// parseLine parses a raw log line into a LogEntry.
// Podman log format: [stream_type] timestamp message
// The stream type is encoded in the first byte: 1=stdout, 2=stderr
func (s *streamer) parseLine(deploymentID string, line string) *LogEntry {
	entry := &LogEntry{
		DeploymentID: deploymentID,
		Timestamp:    time.Now(),
		Source:       "stdout",
		Level:        "info",
		Message:      line,
	}

	// Try to parse Podman multiplexed stream format
	// First 8 bytes are header: [stream_type(1), 0, 0, 0, size(4)]
	if len(line) >= 8 {
		streamType := line[0]
		switch streamType {
		case 1:
			entry.Source = "stdout"
		case 2:
			entry.Source = "stderr"
		}
		// Skip the 8-byte header if present
		if streamType == 1 || streamType == 2 {
			if len(line) > 8 {
				entry.Message = line[8:]
			} else {
				entry.Message = ""
			}
		}
	}

	// Detect log level from message content
	entry.Level = detectLogLevel(entry.Message)

	// Try to parse timestamp from message if present
	entry.Timestamp = parseTimestamp(entry.Message, entry.Timestamp)

	return entry
}

// detectLogLevel attempts to detect the log level from the message content.
func detectLogLevel(message string) string {
	lower := strings.ToLower(message)

	// Check for common log level patterns
	if strings.Contains(lower, "error") || strings.Contains(lower, "err]") ||
		strings.Contains(lower, "[error]") || strings.Contains(lower, "fatal") {
		return "error"
	}
	if strings.Contains(lower, "warn") || strings.Contains(lower, "[warn]") ||
		strings.Contains(lower, "warning") {
		return "warn"
	}
	if strings.Contains(lower, "debug") || strings.Contains(lower, "[debug]") {
		return "debug"
	}

	return "info"
}

// parseTimestamp attempts to parse a timestamp from the beginning of a log message.
// Returns the parsed timestamp or the default if parsing fails.
func parseTimestamp(message string, defaultTime time.Time) time.Time {
	// Common timestamp formats
	formats := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02T15:04:05.000Z",
		"2006-01-02 15:04:05",
		"2006/01/02 15:04:05",
	}

	// Try to find a timestamp at the beginning of the message
	for _, format := range formats {
		if len(message) >= len(format) {
			if t, err := time.Parse(format, message[:len(format)]); err == nil {
				return t
			}
		}
	}

	return defaultTime
}


// Stream returns a channel of log entries for a deployment.
func (s *streamer) Stream(ctx context.Context, deploymentID string, opts StreamOptions) (<-chan *LogEntry, error) {
	s.mu.RLock()
	state, ok := s.captures[deploymentID]
	s.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("deployment %s is not being captured", deploymentID)
	}

	ch := make(chan *LogEntry, 100)

	// Send tail lines first if requested
	if opts.TailLines > 0 {
		state.mu.RLock()
		entries := state.entries
		start := len(entries) - opts.TailLines
		if start < 0 {
			start = 0
		}
		tailEntries := make([]*LogEntry, len(entries)-start)
		copy(tailEntries, entries[start:])
		state.mu.RUnlock()

		// Send tail entries
		go func() {
			for _, entry := range tailEntries {
				select {
				case <-ctx.Done():
					close(ch)
					return
				case ch <- entry:
				}
			}

			// If not following, close the channel after sending tail
			if !opts.Follow {
				close(ch)
				return
			}

			// Subscribe for new entries
			state.subMu.Lock()
			state.subscribers = append(state.subscribers, ch)
			state.subMu.Unlock()

			// Wait for context cancellation
			<-ctx.Done()

			// Unsubscribe
			state.subMu.Lock()
			for i, sub := range state.subscribers {
				if sub == ch {
					state.subscribers = append(state.subscribers[:i], state.subscribers[i+1:]...)
					break
				}
			}
			state.subMu.Unlock()

			close(ch)
		}()
	} else if opts.Follow {
		// Subscribe for new entries only
		state.subMu.Lock()
		state.subscribers = append(state.subscribers, ch)
		state.subMu.Unlock()

		go func() {
			<-ctx.Done()

			// Unsubscribe
			state.subMu.Lock()
			for i, sub := range state.subscribers {
				if sub == ch {
					state.subscribers = append(state.subscribers[:i], state.subscribers[i+1:]...)
					break
				}
			}
			state.subMu.Unlock()

			close(ch)
		}()
	} else {
		// No tail, no follow - just close immediately
		close(ch)
	}

	return ch, nil
}

// GetTail returns the last N log entries for a deployment.
func (s *streamer) GetTail(deploymentID string, lines int) ([]*LogEntry, error) {
	s.mu.RLock()
	state, ok := s.captures[deploymentID]
	s.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("deployment %s is not being captured", deploymentID)
	}

	state.mu.RLock()
	defer state.mu.RUnlock()

	entries := state.entries
	if lines <= 0 || lines > len(entries) {
		lines = len(entries)
	}

	start := len(entries) - lines
	if start < 0 {
		start = 0
	}

	result := make([]*LogEntry, len(entries)-start)
	copy(result, entries[start:])

	return result, nil
}
