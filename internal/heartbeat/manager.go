// Package heartbeat provides functionality for node registration and heartbeat management.
package heartbeat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/narvanalabs/node-agent/internal/nix"
	"github.com/narvanalabs/node-agent/internal/resources"
)

// NodeInfo contains information about this node for registration and heartbeats.
type NodeInfo struct {
	ID                string                     `json:"id"`
	Hostname          string                     `json:"hostname"`
	Address           string                     `json:"address"`
	GRPCPort          int                        `json:"grpc_port"`
	Resources         *resources.ResourceMetrics `json:"resources"`
	CachedPaths       []string                   `json:"cached_paths,omitempty"`
	AvailableSlots    int32                      `json:"available_slots"`
	ActiveDeployments int32                      `json:"active_deployments"`
}

// HeartbeatMessage is the message sent to the control plane.
type HeartbeatMessage struct {
	NodeInfo  *NodeInfo `json:"node_info"`
	Timestamp int64     `json:"timestamp"`
}

// RegistrationRequest is sent when the node first registers with the control plane.
type RegistrationRequest struct {
	NodeInfo *NodeInfo `json:"node_info"`
}

// RegistrationResponse is returned by the control plane after registration.
type RegistrationResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	NodeID  string `json:"node_id,omitempty"` // Assigned node ID if not provided
}

// CapacityProvider provides capacity information for heartbeats.
type CapacityProvider interface {
	// AvailableSlots returns the number of available deployment slots.
	AvailableSlots() int32
	// ActiveDeployments returns the current number of active deployments.
	ActiveDeployments() int32
}

// Manager defines the interface for heartbeat management.
type Manager interface {
	// Start begins the heartbeat loop and registration process.
	Start(ctx context.Context) error
	// Stop gracefully stops the heartbeat manager.
	Stop() error
	// GetNodeInfo returns the current node information.
	GetNodeInfo() *NodeInfo
	// IsRegistered returns whether the node is registered with the control plane.
	IsRegistered() bool
}


// Config holds configuration for the HeartbeatManager.
type Config struct {
	// NodeID is the unique identifier for this node (auto-generated if empty).
	NodeID string
	// Hostname is the node's hostname.
	Hostname string
	// Address is the node's address (IP or hostname) for the control plane to reach it.
	Address string
	// GRPCPort is the port the node's gRPC server listens on.
	GRPCPort int
	// ControlPlaneAddr is the address of the control plane.
	ControlPlaneAddr string
	// HeartbeatInterval is the interval between heartbeats.
	HeartbeatInterval time.Duration
	// InitialBackoff is the initial backoff duration for retries.
	InitialBackoff time.Duration
	// MaxBackoff is the maximum backoff duration for retries.
	MaxBackoff time.Duration
}

// DefaultConfig returns a Config with default values.
func DefaultConfig() *Config {
	return &Config{
		HeartbeatInterval: 10 * time.Second,
		InitialBackoff:    1 * time.Second,
		MaxBackoff:        60 * time.Second,
	}
}

// HeartbeatManager implements the Manager interface.
type HeartbeatManager struct {
	config            *Config
	resourceCollector resources.Collector
	nixFetcher        nix.Fetcher
	capacityProvider  CapacityProvider
	httpClient        *http.Client

	nodeInfo   *NodeInfo
	registered bool
	mu         sync.RWMutex

	stopCh   chan struct{}
	doneCh   chan struct{}
	running  bool
	runMu    sync.Mutex
}

// NewHeartbeatManager creates a new HeartbeatManager.
func NewHeartbeatManager(
	config *Config,
	resourceCollector resources.Collector,
	nixFetcher nix.Fetcher,
) *HeartbeatManager {
	if config.InitialBackoff == 0 {
		config.InitialBackoff = 1 * time.Second
	}
	if config.MaxBackoff == 0 {
		config.MaxBackoff = 60 * time.Second
	}

	return &HeartbeatManager{
		config:            config,
		resourceCollector: resourceCollector,
		nixFetcher:        nixFetcher,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		nodeInfo: &NodeInfo{
			ID:       config.NodeID,
			Hostname: config.Hostname,
			Address:  config.Address,
			GRPCPort: config.GRPCPort,
		},
	}
}

// NewHeartbeatManagerWithCapacity creates a new HeartbeatManager with capacity tracking.
func NewHeartbeatManagerWithCapacity(
	config *Config,
	resourceCollector resources.Collector,
	nixFetcher nix.Fetcher,
	capacityProvider CapacityProvider,
) *HeartbeatManager {
	mgr := NewHeartbeatManager(config, resourceCollector, nixFetcher)
	mgr.capacityProvider = capacityProvider
	return mgr
}

// SetCapacityProvider sets the capacity provider for the heartbeat manager.
func (m *HeartbeatManager) SetCapacityProvider(provider CapacityProvider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.capacityProvider = provider
}


// Start begins the heartbeat loop and registration process.
// It first attempts to register with the control plane, then starts sending heartbeats.
func (m *HeartbeatManager) Start(ctx context.Context) error {
	m.runMu.Lock()
	if m.running {
		m.runMu.Unlock()
		return fmt.Errorf("heartbeat manager already running")
	}
	m.running = true
	m.stopCh = make(chan struct{})
	m.doneCh = make(chan struct{})
	m.runMu.Unlock()

	go m.run(ctx)
	return nil
}

// Stop gracefully stops the heartbeat manager.
func (m *HeartbeatManager) Stop() error {
	m.runMu.Lock()
	if !m.running {
		m.runMu.Unlock()
		return nil
	}
	m.runMu.Unlock()

	close(m.stopCh)
	<-m.doneCh

	m.runMu.Lock()
	m.running = false
	m.runMu.Unlock()

	return nil
}

// GetNodeInfo returns the current node information.
func (m *HeartbeatManager) GetNodeInfo() *NodeInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()

	// Return a copy to prevent external modification
	info := *m.nodeInfo
	if m.nodeInfo.Resources != nil {
		resCopy := *m.nodeInfo.Resources
		info.Resources = &resCopy
	}
	if m.nodeInfo.CachedPaths != nil {
		info.CachedPaths = make([]string, len(m.nodeInfo.CachedPaths))
		copy(info.CachedPaths, m.nodeInfo.CachedPaths)
	}
	return &info
}

// IsRegistered returns whether the node is registered with the control plane.
func (m *HeartbeatManager) IsRegistered() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.registered
}

// run is the main loop that handles registration and heartbeats.
func (m *HeartbeatManager) run(ctx context.Context) {
	defer close(m.doneCh)

	// First, attempt registration with exponential backoff
	m.registerWithBackoff(ctx)

	// Start heartbeat loop
	ticker := time.NewTicker(m.config.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.sendHeartbeat(ctx)
		}
	}
}


// registerWithBackoff attempts to register with the control plane using exponential backoff.
func (m *HeartbeatManager) registerWithBackoff(ctx context.Context) {
	backoff := m.config.InitialBackoff

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		default:
		}

		// Update node info before registration
		if err := m.updateNodeInfo(); err != nil {
			log.Printf("Failed to update node info: %v", err)
		}

		err := m.register(ctx)
		if err == nil {
			m.mu.Lock()
			m.registered = true
			m.mu.Unlock()
			log.Printf("Successfully registered with control plane")
			return
		}

		log.Printf("Failed to register with control plane: %v, retrying in %v", err, backoff)

		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case <-time.After(backoff):
		}

		// Exponential backoff with max limit
		backoff = backoff * 2
		if backoff > m.config.MaxBackoff {
			backoff = m.config.MaxBackoff
		}
	}
}

// register sends a registration request to the control plane.
func (m *HeartbeatManager) register(ctx context.Context) error {
	m.mu.RLock()
	nodeInfo := m.nodeInfo
	m.mu.RUnlock()

	req := &RegistrationRequest{
		NodeInfo: nodeInfo,
	}

	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("failed to marshal registration request: %w", err)
	}

	url := fmt.Sprintf("%s/api/v1/nodes/register", m.config.ControlPlaneAddr)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("failed to send registration request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("registration failed with status %d", resp.StatusCode)
	}

	var regResp RegistrationResponse
	if err := json.NewDecoder(resp.Body).Decode(&regResp); err != nil {
		return fmt.Errorf("failed to decode registration response: %w", err)
	}

	if !regResp.Success {
		return fmt.Errorf("registration rejected: %s", regResp.Message)
	}

	// Update node ID if assigned by control plane
	if regResp.NodeID != "" && m.nodeInfo.ID == "" {
		m.mu.Lock()
		m.nodeInfo.ID = regResp.NodeID
		m.mu.Unlock()
	}

	return nil
}


// sendHeartbeat sends a heartbeat message to the control plane.
func (m *HeartbeatManager) sendHeartbeat(ctx context.Context) {
	// Update node info before sending heartbeat
	if err := m.updateNodeInfo(); err != nil {
		log.Printf("Failed to update node info for heartbeat: %v", err)
	}

	m.mu.RLock()
	nodeInfo := m.nodeInfo
	m.mu.RUnlock()

	msg := &HeartbeatMessage{
		NodeInfo:  nodeInfo,
		Timestamp: time.Now().UnixNano(),
	}

	body, err := json.Marshal(msg)
	if err != nil {
		log.Printf("Failed to marshal heartbeat message: %v", err)
		return
	}

	url := fmt.Sprintf("%s/api/v1/nodes/%s/heartbeat", m.config.ControlPlaneAddr, nodeInfo.ID)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		log.Printf("Failed to create heartbeat request: %v", err)
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		log.Printf("Failed to send heartbeat: %v", err)
		// Continue operating even if heartbeat fails
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		log.Printf("Heartbeat failed with status %d", resp.StatusCode)
		// If we get a 404, we may need to re-register
		if resp.StatusCode == http.StatusNotFound {
			m.mu.Lock()
			m.registered = false
			m.mu.Unlock()
			// Trigger re-registration in background
			go m.registerWithBackoff(ctx)
		}
	}
}

// updateNodeInfo updates the node info with current resource metrics and cached paths.
func (m *HeartbeatManager) updateNodeInfo() error {
	// Collect resource metrics
	var metrics *resources.ResourceMetrics
	if m.resourceCollector != nil {
		var err error
		metrics, err = m.resourceCollector.Collect()
		if err != nil {
			return fmt.Errorf("failed to collect resource metrics: %w", err)
		}
	}

	// Get cached Nix paths
	var cachedPaths []string
	if m.nixFetcher != nil {
		var err error
		cachedPaths, err = m.nixFetcher.ListCachedPaths()
		if err != nil {
			// Log but don't fail - cached paths are optional
			log.Printf("Failed to list cached paths: %v", err)
		}
	}

	// Get capacity information (Requirement 14.5)
	var availableSlots, activeDeployments int32
	if m.capacityProvider != nil {
		availableSlots = m.capacityProvider.AvailableSlots()
		activeDeployments = m.capacityProvider.ActiveDeployments()
	}

	m.mu.Lock()
	m.nodeInfo.Resources = metrics
	m.nodeInfo.CachedPaths = cachedPaths
	m.nodeInfo.AvailableSlots = availableSlots
	m.nodeInfo.ActiveDeployments = activeDeployments
	m.mu.Unlock()

	return nil
}

// BuildHeartbeatMessage creates a heartbeat message with current node info.
// This is useful for testing and external access to heartbeat data.
func (m *HeartbeatManager) BuildHeartbeatMessage() (*HeartbeatMessage, error) {
	if err := m.updateNodeInfo(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	return &HeartbeatMessage{
		NodeInfo:  m.nodeInfo,
		Timestamp: time.Now().UnixNano(),
	}, nil
}
