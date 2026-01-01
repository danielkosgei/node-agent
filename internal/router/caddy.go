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
	routesExist := false
	if err == nil && getResp.StatusCode == http.StatusOK {
		defer getResp.Body.Close()
		if err := json.NewDecoder(getResp.Body).Decode(&existingRoutes); err != nil {
			r.logger.Debug("could not decode existing routes, will append", "error", err)
			existingRoutes = nil
		} else {
			routesExist = true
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

	// Use PATCH if routes exist, POST if they don't
	// Caddy's API returns 409 Conflict if you PUT to an existing key
	putURL := fmt.Sprintf("%s/config/apps/http/servers/%s/routes", r.adminURL, serverName)
	method := "POST"
	if routesExist {
		method = "PATCH"
	}
	req, err := http.NewRequestWithContext(ctx, method, putURL, bytes.NewReader(routesJSON))
	if err != nil {
		return fmt.Errorf("creating %s request: %w", method, err)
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

// RegisterCustomDomain adds a route for a custom domain (including wildcard domains).
// For wildcard domains (*.example.com), Caddy will match all subdomains.
func (r *CaddyRouter) RegisterCustomDomain(ctx context.Context, domain string, port int, isWildcard bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Find the server listening on port 8088
	serverName, err := r.findServerForPort(ctx, 8088)
	if err != nil {
		serverName = "srv0"
		r.logger.Debug("could not find server for port 8088, using default",
			"error", err,
			"fallback", serverName,
		)
	}

	// Build the host matcher
	// For wildcard domains, Caddy uses the format *.example.com
	hostMatcher := domain

	// Create route config with match and handle
	routeConfig := map[string]interface{}{
		"match": []map[string]interface{}{
			{"host": []string{hostMatcher}},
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

	// Get existing routes first
	getURL := fmt.Sprintf("%s/config/apps/http/servers/%s/routes", r.adminURL, serverName)
	getReq, err := http.NewRequestWithContext(ctx, "GET", getURL, nil)
	if err != nil {
		return fmt.Errorf("creating GET request: %w", err)
	}

	getResp, err := r.client.Do(getReq)
	var existingRoutes []interface{}
	routesExist := false
	if err == nil && getResp.StatusCode == http.StatusOK {
		defer getResp.Body.Close()
		if err := json.NewDecoder(getResp.Body).Decode(&existingRoutes); err != nil {
			r.logger.Debug("could not decode existing routes, will append", "error", err)
			existingRoutes = nil
		} else {
			routesExist = true
		}
	} else if getResp != nil {
		getResp.Body.Close()
	}

	// For wildcard domains, insert at the end (lower priority)
	// For specific domains, insert at the beginning (higher priority)
	var allRoutes []interface{}
	if isWildcard {
		// Wildcard routes go at the end
		if existingRoutes != nil {
			allRoutes = append(existingRoutes, routeConfig)
		} else {
			allRoutes = []interface{}{routeConfig}
		}
	} else {
		// Specific domain routes go at the beginning
		if existingRoutes != nil {
			allRoutes = append([]interface{}{routeConfig}, existingRoutes...)
		} else {
			allRoutes = []interface{}{routeConfig}
		}
	}

	routesJSON, err := json.Marshal(allRoutes)
	if err != nil {
		return fmt.Errorf("marshaling routes: %w", err)
	}

	// Use PATCH if routes exist, POST if they don't
	putURL := fmt.Sprintf("%s/config/apps/http/servers/%s/routes", r.adminURL, serverName)
	method := "POST"
	if routesExist {
		method = "PATCH"
	}
	req, err := http.NewRequestWithContext(ctx, method, putURL, bytes.NewReader(routesJSON))
	if err != nil {
		return fmt.Errorf("creating %s request: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := r.client.Do(req)
	if err != nil {
		r.logger.Warn("failed to register custom domain with Caddy",
			"domain", domain,
			"port", port,
			"is_wildcard", isWildcard,
			"error", err,
		)
		return nil
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		r.logger.Warn("Caddy custom domain registration failed",
			"status", resp.StatusCode,
			"body", string(body),
		)
		return nil
	}

	r.logger.Info("registered custom domain",
		"domain", domain,
		"port", port,
		"is_wildcard", isWildcard,
	)

	return nil
}

// UnregisterCustomDomain removes a custom domain route from Caddy.
func (r *CaddyRouter) UnregisterCustomDomain(ctx context.Context, domain string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Find the server
	serverName, err := r.findServerForPort(ctx, 8088)
	if err != nil {
		serverName = "srv0"
	}

	// Get existing routes
	getURL := fmt.Sprintf("%s/config/apps/http/servers/%s/routes", r.adminURL, serverName)
	getReq, err := http.NewRequestWithContext(ctx, "GET", getURL, nil)
	if err != nil {
		return fmt.Errorf("creating GET request: %w", err)
	}

	getResp, err := r.client.Do(getReq)
	if err != nil {
		r.logger.Warn("failed to get routes from Caddy", "error", err)
		return nil
	}
	defer getResp.Body.Close()

	if getResp.StatusCode != http.StatusOK {
		return nil
	}

	var existingRoutes []interface{}
	if err := json.NewDecoder(getResp.Body).Decode(&existingRoutes); err != nil {
		return nil
	}

	// Filter out the route for this domain
	var filteredRoutes []interface{}
	for _, route := range existingRoutes {
		routeMap, ok := route.(map[string]interface{})
		if !ok {
			filteredRoutes = append(filteredRoutes, route)
			continue
		}

		// Check if this route matches the domain
		matches, ok := routeMap["match"].([]interface{})
		if !ok || len(matches) == 0 {
			filteredRoutes = append(filteredRoutes, route)
			continue
		}

		matchMap, ok := matches[0].(map[string]interface{})
		if !ok {
			filteredRoutes = append(filteredRoutes, route)
			continue
		}

		hosts, ok := matchMap["host"].([]interface{})
		if !ok || len(hosts) == 0 {
			filteredRoutes = append(filteredRoutes, route)
			continue
		}

		// Check if any host matches the domain we're removing
		shouldRemove := false
		for _, h := range hosts {
			if fmt.Sprintf("%v", h) == domain {
				shouldRemove = true
				break
			}
		}

		if !shouldRemove {
			filteredRoutes = append(filteredRoutes, route)
		}
	}

	// PUT the filtered routes back (use PATCH since routes already exist)
	routesJSON, err := json.Marshal(filteredRoutes)
	if err != nil {
		return fmt.Errorf("marshaling routes: %w", err)
	}

	putURL := fmt.Sprintf("%s/config/apps/http/servers/%s/routes", r.adminURL, serverName)
	req, err := http.NewRequestWithContext(ctx, "PATCH", putURL, bytes.NewReader(routesJSON))
	if err != nil {
		return fmt.Errorf("creating PATCH request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := r.client.Do(req)
	if err != nil {
		r.logger.Warn("failed to unregister custom domain from Caddy", "domain", domain, "error", err)
		return nil
	}
	defer resp.Body.Close()

	r.logger.Info("unregistered custom domain", "domain", domain)
	return nil
}


