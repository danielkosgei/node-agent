// Package health provides health checking functionality for deployments.
package health

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/narvanalabs/node-agent/internal/models"
)

// Checker performs HTTP health checks on deployments.
type Checker interface {
	// Start begins the background health checking loop.
	Start(ctx context.Context) error
	// Stop stops the health checker and cleans up resources.
	Stop() error
	// RegisterDeployment registers a deployment for health checking.
	RegisterDeployment(deploymentID string, config *models.HealthCheckConfig) error
	// UnregisterDeployment removes a deployment from health checking.
	UnregisterDeployment(deploymentID string) error
	// GetHealth returns the current health status of a deployment.
	GetHealth(deploymentID string) models.HealthStatus
}

// deploymentHealth tracks health state for a single deployment.
type deploymentHealth struct {
	config             *models.HealthCheckConfig
	status             models.HealthStatus
	consecutiveFailures int
	lastCheck          time.Time
	stopCh             chan struct{}
}

// checker implements the Checker interface.
type checker struct {
	mu          sync.RWMutex
	deployments map[string]*deploymentHealth
	httpClient  *http.Client
	running     bool
	stopCh      chan struct{}
	wg          sync.WaitGroup
}

// NewChecker creates a new health checker instance.
func NewChecker() Checker {
	return &checker{
		deployments: make(map[string]*deploymentHealth),
		httpClient: &http.Client{
			Timeout: 10 * time.Second, // Default timeout, overridden per-check
		},
		stopCh: make(chan struct{}),
	}
}


// Start begins the background health checking loop.
// It returns an error if the checker is already running.
func (c *checker) Start(ctx context.Context) error {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return fmt.Errorf("health checker already running")
	}
	c.running = true
	c.stopCh = make(chan struct{})
	c.mu.Unlock()

	// The main loop just keeps the checker alive
	// Individual deployment checks are started when registered
	go func() {
		<-ctx.Done()
		c.Stop()
	}()

	return nil
}

// Stop stops the health checker and all deployment health check loops.
func (c *checker) Stop() error {
	c.mu.Lock()
	if !c.running {
		c.mu.Unlock()
		return nil
	}
	c.running = false
	close(c.stopCh)

	// Stop all individual deployment health checks
	for _, dh := range c.deployments {
		if dh.stopCh != nil {
			close(dh.stopCh)
		}
	}
	c.mu.Unlock()

	// Wait for all goroutines to finish
	c.wg.Wait()
	return nil
}

// RegisterDeployment registers a deployment for health checking.
// If the deployment is already registered, it updates the configuration.
func (c *checker) RegisterDeployment(deploymentID string, config *models.HealthCheckConfig) error {
	if config == nil {
		return fmt.Errorf("health check config cannot be nil")
	}
	if deploymentID == "" {
		return fmt.Errorf("deployment ID cannot be empty")
	}
	if config.Port <= 0 || config.Port > 65535 {
		return fmt.Errorf("invalid health check port: %d", config.Port)
	}
	if config.IntervalSeconds <= 0 {
		return fmt.Errorf("interval must be positive")
	}
	if config.TimeoutSeconds <= 0 {
		return fmt.Errorf("timeout must be positive")
	}
	if config.Retries <= 0 {
		return fmt.Errorf("retries must be positive")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// If already registered, stop the existing check loop
	if existing, ok := c.deployments[deploymentID]; ok {
		if existing.stopCh != nil {
			close(existing.stopCh)
		}
	}

	dh := &deploymentHealth{
		config: config,
		status: models.HealthStatusUnknown,
		stopCh: make(chan struct{}),
	}
	c.deployments[deploymentID] = dh

	// Start health check loop if checker is running
	if c.running {
		c.wg.Add(1)
		go c.runHealthCheckLoop(deploymentID, dh)
	}

	return nil
}


// UnregisterDeployment removes a deployment from health checking.
func (c *checker) UnregisterDeployment(deploymentID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	dh, ok := c.deployments[deploymentID]
	if !ok {
		return nil // Not an error if not registered
	}

	// Stop the health check loop
	if dh.stopCh != nil {
		close(dh.stopCh)
	}

	delete(c.deployments, deploymentID)
	return nil
}

// GetHealth returns the current health status of a deployment.
// Returns HealthStatusUnknown if the deployment is not registered.
func (c *checker) GetHealth(deploymentID string) models.HealthStatus {
	c.mu.RLock()
	defer c.mu.RUnlock()

	dh, ok := c.deployments[deploymentID]
	if !ok {
		return models.HealthStatusUnknown
	}
	return dh.status
}

// runHealthCheckLoop runs the health check loop for a single deployment.
func (c *checker) runHealthCheckLoop(deploymentID string, dh *deploymentHealth) {
	defer c.wg.Done()

	interval := time.Duration(dh.config.IntervalSeconds) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Perform initial health check
	c.performHealthCheck(deploymentID, dh)

	for {
		select {
		case <-dh.stopCh:
			return
		case <-c.stopCh:
			return
		case <-ticker.C:
			c.performHealthCheck(deploymentID, dh)
		}
	}
}

// performHealthCheck performs a single HTTP health check.
func (c *checker) performHealthCheck(deploymentID string, dh *deploymentHealth) {
	url := fmt.Sprintf("http://localhost:%d%s", dh.config.Port, dh.config.Path)

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(dh.config.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		c.recordFailure(deploymentID, dh)
		return
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.recordFailure(deploymentID, dh)
		return
	}
	defer resp.Body.Close()

	// Consider 2xx status codes as healthy
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		c.recordSuccess(deploymentID, dh)
	} else {
		c.recordFailure(deploymentID, dh)
	}
}

// recordSuccess records a successful health check.
func (c *checker) recordSuccess(deploymentID string, dh *deploymentHealth) {
	c.mu.Lock()
	defer c.mu.Unlock()

	dh.consecutiveFailures = 0
	dh.status = models.HealthStatusHealthy
	dh.lastCheck = time.Now()
}

// recordFailure records a failed health check.
func (c *checker) recordFailure(deploymentID string, dh *deploymentHealth) {
	c.mu.Lock()
	defer c.mu.Unlock()

	dh.consecutiveFailures++
	dh.lastCheck = time.Now()

	// Mark as unhealthy after reaching retry count
	if dh.consecutiveFailures >= dh.config.Retries {
		dh.status = models.HealthStatusUnhealthy
	}
}
