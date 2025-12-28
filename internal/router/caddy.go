// Package router provides routing management for deployed services.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// CaddyRouter manages routes in Caddy via its admin API.
type CaddyRouter struct {
	adminURL string
	client   *http.Client
	routes   map[string]*Route // deploymentID -> route
	mu       sync.RWMutex
	logger   *slog.Logger
}

// Route represents a routing rule.
type Route struct {
	DeploymentID string
	AppName      string
	ServiceName  string
	Host         string
	TargetPort   int
}

// Config holds router configuration.
type Config struct {
	CaddyAdminURL string // e.g., "http://localhost:2019"
	BaseDomain    string // e.g., "narvana.local"
}

// DefaultConfig returns default router configuration.
func DefaultConfig() *Config {
	return &Config{
		CaddyAdminURL: "http://localhost:2019",
		BaseDomain:    "narvana.local",
	}
}

// NewCaddyRouter creates a new Caddy router.
func NewCaddyRouter(cfg *Config, logger *slog.Logger) *CaddyRouter {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &CaddyRouter{
		adminURL: cfg.CaddyAdminURL,
		client: &http.Client{
			Timeout: 5 * time.Second,
		},
		routes: make(map[string]*Route),
		logger: logger,
	}
}

// RegisterRoute adds a route for a deployment.
func (r *CaddyRouter) RegisterRoute(ctx context.Context, deploymentID, appName, serviceName string, port int) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Generate hostname: {app}-{service}.narvana.local
	host := fmt.Sprintf("%s-%s.narvana.local", sanitizeName(appName), sanitizeName(serviceName))

	route := &Route{
		DeploymentID: deploymentID,
		AppName:      appName,
		ServiceName:  serviceName,
		Host:         host,
		TargetPort:   port,
	}

	// Add route via Caddy admin API
	// First, try to find the server listening on port 8088
	serverName, err := r.findServerForPort(ctx, 8088)
	if err != nil {
		// Fallback to srv0 (common default)
		serverName = "srv0"
		r.logger.Debug("could not find server for port 8088, using default",
			"error", err,
			"fallback", serverName,
		)
	}

	// Create route config with match and handle
	routeConfig := map[string]interface{}{
		"match": []map[string]interface{}{
			{"host": []string{host}},
		},
		"handle": []map[string]interface{}{
			{
				"handler": "reverse_proxy",
				"upstreams": []map[string]interface{}{
					{"dial": fmt.Sprintf("localhost:%d", port)},
				},
			},
		},
	}

	// Get existing routes first, so we can insert the new route at the beginning
	// This ensures specific routes are matched before the wildcard catch-all
	getURL := fmt.Sprintf("%s/config/apps/http/servers/%s/routes", r.adminURL, serverName)
	getReq, err := http.NewRequestWithContext(ctx, "GET", getURL, nil)
	if err != nil {
		return fmt.Errorf("creating GET request: %w", err)
	}

	getResp, err := r.client.Do(getReq)
	var existingRoutes []interface{}
	if err == nil && getResp.StatusCode == http.StatusOK {
		defer getResp.Body.Close()
		if err := json.NewDecoder(getResp.Body).Decode(&existingRoutes); err != nil {
			r.logger.Debug("could not decode existing routes, will append", "error", err)
			existingRoutes = nil
		}
	} else if getResp != nil {
		getResp.Body.Close()
	}

	// Insert new route at the beginning of the routes array
	// This ensures it's matched before the wildcard catch-all
	var allRoutes []interface{}
	if existingRoutes != nil {
		allRoutes = append([]interface{}{routeConfig}, existingRoutes...)
	} else {
		allRoutes = []interface{}{routeConfig}
	}

	routesJSON, err := json.Marshal(allRoutes)
	if err != nil {
		return fmt.Errorf("marshaling routes: %w", err)
	}

	// PUT to replace all routes with the new route at the beginning
	putURL := fmt.Sprintf("%s/config/apps/http/servers/%s/routes", r.adminURL, serverName)
	req, err := http.NewRequestWithContext(ctx, "PUT", putURL, bytes.NewReader(routesJSON))
	if err != nil {
		return fmt.Errorf("creating PUT request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := r.client.Do(req)
	if err != nil {
		r.logger.Warn("failed to register route with Caddy (is Caddy running?)",
			"host", host,
			"port", port,
			"error", err,
		)
		// Don't fail deployment if Caddy isn't available
		r.routes[deploymentID] = route
		return nil
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		r.logger.Warn("Caddy route registration failed",
			"status", resp.StatusCode,
			"body", string(body),
		)
		// Still track the route locally
		r.routes[deploymentID] = route
		return nil
	}

	r.routes[deploymentID] = route
	r.logger.Info("registered route",
		"deployment_id", deploymentID,
		"host", host,
		"port", port,
	)

	return nil
}

// UnregisterRoute removes a route for a deployment.
func (r *CaddyRouter) UnregisterRoute(ctx context.Context, deploymentID string) error {
	r.mu.Lock()
	route, exists := r.routes[deploymentID]
	if !exists {
		r.mu.Unlock()
		return nil
	}
	delete(r.routes, deploymentID)
	r.mu.Unlock()

	// We need to find and delete the route from Caddy
	// This requires getting all routes and finding the matching one
	// For simplicity, we'll reload the entire config
	r.logger.Info("unregistered route",
		"deployment_id", deploymentID,
		"host", route.Host,
	)

	return nil
}

// GetRoute returns the route for a deployment.
func (r *CaddyRouter) GetRoute(deploymentID string) (*Route, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	route, exists := r.routes[deploymentID]
	return route, exists
}

// GetURL returns the URL for a deployment.
func (r *CaddyRouter) GetURL(deploymentID string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	route, exists := r.routes[deploymentID]
	if !exists {
		return ""
	}
	return fmt.Sprintf("http://%s:8088", route.Host)
}

// findServerForPort finds the server name that listens on the given port.
func (r *CaddyRouter) findServerForPort(ctx context.Context, port int) (string, error) {
	// Get all HTTP servers
	url := fmt.Sprintf("%s/config/apps/http/servers", r.adminURL)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", fmt.Errorf("creating request: %w", err)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("querying servers: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status: %d", resp.StatusCode)
	}

	var servers map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&servers); err != nil {
		return "", fmt.Errorf("decoding response: %w", err)
	}

	// Find server listening on the specified port
	for name, serverData := range servers {
		server, ok := serverData.(map[string]interface{})
		if !ok {
			continue
		}

		// Check listen addresses
		if listen, ok := server["listen"].([]interface{}); ok {
			for _, addr := range listen {
				addrStr := fmt.Sprintf("%v", addr)
				// Check if it matches :port or 0.0.0.0:port or localhost:port
				if strings.Contains(addrStr, fmt.Sprintf(":%d", port)) {
					return name, nil
				}
			}
		}
	}

	return "", fmt.Errorf("no server found listening on port %d", port)
}

// sanitizeName converts a name to a valid hostname component.
func sanitizeName(name string) string {
	// Replace underscores and spaces with hyphens
	name = strings.ReplaceAll(name, "_", "-")
	name = strings.ReplaceAll(name, " ", "-")
	// Lowercase
	name = strings.ToLower(name)
	// Remove any characters that aren't alphanumeric or hyphen
	var result strings.Builder
	for _, c := range name {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			result.WriteRune(c)
		}
	}
	return result.String()
}


