// Package podman provides a client for interacting with the Podman REST API.
package podman

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/narvanalabs/node-agent/internal/models"
)

// Mount defines a volume mount for a container.
type Mount struct {
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
	Type        string `json:"Type"` // bind, volume, tmpfs
	ReadOnly    bool   `json:"ReadOnly,omitempty"`
}

// ContainerSpec defines the specification for creating a container.
type ContainerSpec struct {
	Name         string              `json:"name"`
	Image        string              `json:"image,omitempty"`         // For OCI mode
	Command      []string            `json:"command,omitempty"`       // For Pure Nix mode
	Env          map[string]string   `json:"env,omitempty"`
	Mounts       []Mount             `json:"mounts,omitempty"`
	PortMappings []models.PortMapping `json:"port_mappings,omitempty"`
	Resources    models.ResourceLimits `json:"resources"`
	Labels       map[string]string   `json:"labels,omitempty"`
}

// ContainerInfo represents information about a container.
type ContainerInfo struct {
	ID           string                `json:"Id"`
	Name         string                `json:"Name"`
	Image        string                `json:"Image"`
	State        string                `json:"State"`
	Status       string                `json:"Status"`
	Created      time.Time             `json:"Created"`
	Labels       map[string]string     `json:"Labels"`
	PortMappings []models.PortMapping  `json:"port_mappings,omitempty"`
	ExitCode     int                   `json:"exit_code"` // Exit code from container state
}

// LogOptions defines options for retrieving container logs.
type LogOptions struct {
	Follow bool
	Tail   int
	Since  time.Time
}

// Client defines the interface for Podman operations.
type Client interface {
	// Health checks
	Ping(ctx context.Context) error
	IsRootless(ctx context.Context) (bool, error)

	// Container lifecycle
	CreateContainer(ctx context.Context, spec *ContainerSpec) (string, error)
	StartContainer(ctx context.Context, containerID string) error
	StopContainer(ctx context.Context, containerID string, timeout time.Duration) error
	RemoveContainer(ctx context.Context, containerID string, force bool) error

	// Container inspection
	InspectContainer(ctx context.Context, containerID string) (*ContainerInfo, error)
	ListContainers(ctx context.Context, filters map[string]string) ([]*ContainerInfo, error)

	// Image operations
	PullImage(ctx context.Context, imageRef string) error

	// Logs
	GetLogs(ctx context.Context, containerID string, opts LogOptions) (io.ReadCloser, error)
}

// HTTPClient implements the Client interface using the Podman REST API.
type HTTPClient struct {
	socketPath string
	httpClient *http.Client
	apiVersion string
}

// NewHTTPClient creates a new Podman HTTP client.
func NewHTTPClient(socketPath string) *HTTPClient {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return net.Dial("unix", socketPath)
		},
	}

	return &HTTPClient{
		socketPath: socketPath,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   30 * time.Second,
		},
		apiVersion: "v4.0.0",
	}
}

// baseURL returns the base URL for API requests.
func (c *HTTPClient) baseURL() string {
	return fmt.Sprintf("http://d/%s/libpod", c.apiVersion)
}

// Ping checks if Podman is available and responding.
func (c *HTTPClient) Ping(ctx context.Context) error {
	url := fmt.Sprintf("http://d/%s/libpod/_ping", c.apiVersion)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("creating ping request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("podman unavailable: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("podman ping failed with status: %d", resp.StatusCode)
	}

	return nil
}

// IsRootless checks if Podman is running in rootless mode.
func (c *HTTPClient) IsRootless(ctx context.Context) (bool, error) {
	url := fmt.Sprintf("%s/info", c.baseURL())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, fmt.Errorf("creating info request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("getting podman info: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("podman info failed with status: %d", resp.StatusCode)
	}

	var info struct {
		Host struct {
			Security struct {
				Rootless bool `json:"rootless"`
			} `json:"security"`
		} `json:"host"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return false, fmt.Errorf("decoding info response: %w", err)
	}

	return info.Host.Security.Rootless, nil
}


// podmanCreateRequest represents the request body for creating a container.
type podmanCreateRequest struct {
	Name         string            `json:"name"`
	Image        string            `json:"image,omitempty"`
	Command      []string          `json:"command,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	Mounts       []podmanMount     `json:"mounts,omitempty"`
	PortMappings []podmanPortMapping `json:"portmappings,omitempty"`
	ResourceLimits *podmanResourceLimits `json:"resource_limits,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
}

type podmanMount struct {
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
	Type        string `json:"Type"`
	Options     []string `json:"Options,omitempty"`
}

type podmanPortMapping struct {
	ContainerPort uint16 `json:"container_port"`
	HostPort      uint16 `json:"host_port,omitempty"`
	Protocol      string `json:"protocol,omitempty"`
}

type podmanResourceLimits struct {
	Memory *podmanMemoryLimits `json:"memory,omitempty"`
	CPU    *podmanCPULimits    `json:"cpu,omitempty"`
}

type podmanMemoryLimits struct {
	Limit int64 `json:"limit,omitempty"`
}

type podmanCPULimits struct {
	Quota  int64 `json:"quota,omitempty"`
	Period uint64 `json:"period,omitempty"`
}

// CreateContainer creates a new container with the given specification.
func (c *HTTPClient) CreateContainer(ctx context.Context, spec *ContainerSpec) (string, error) {
	// Convert ContainerSpec to Podman API format
	createReq := podmanCreateRequest{
		Name:    spec.Name,
		Image:   spec.Image,
		Command: spec.Command,
		Env:     spec.Env,
		Labels:  spec.Labels,
	}

	// Convert mounts
	for _, m := range spec.Mounts {
		pm := podmanMount{
			Source:      m.Source,
			Destination: m.Destination,
			Type:        m.Type,
		}
		if m.ReadOnly {
			pm.Options = append(pm.Options, "ro")
		}
		createReq.Mounts = append(createReq.Mounts, pm)
	}

	// Convert port mappings - use host port 0 to let Podman assign a random available port
	for _, p := range spec.PortMappings {
		protocol := p.Protocol
		if protocol == "" {
			protocol = "tcp"
		}
		createReq.PortMappings = append(createReq.PortMappings, podmanPortMapping{
			ContainerPort: uint16(p.ContainerPort),
			HostPort:      0, // Let Podman assign a random available port
			Protocol:      protocol,
		})
	}

	// Set resource limits
	createReq.ResourceLimits = &podmanResourceLimits{
		Memory: &podmanMemoryLimits{
			Limit: spec.Resources.MemoryLimit,
		},
		CPU: &podmanCPULimits{
			Quota:  spec.Resources.CPUQuota,
			Period: uint64(spec.Resources.CPUPeriod),
		},
	}

	body, err := json.Marshal(createReq)
	if err != nil {
		return "", fmt.Errorf("marshaling create request: %w", err)
	}

	url := fmt.Sprintf("%s/containers/create", c.baseURL())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, 
		io.NopCloser(newBytesReader(body)))
	if err != nil {
		return "", fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("creating container: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		respBody, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("create container failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	var result struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("decoding create response: %w", err)
	}

	return result.ID, nil
}

// StartContainer starts a container by ID.
func (c *HTTPClient) StartContainer(ctx context.Context, containerID string) error {
	url := fmt.Sprintf("%s/containers/%s/start", c.baseURL(), containerID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return fmt.Errorf("creating start request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("starting container: %w", err)
	}
	defer resp.Body.Close()

	// 204 No Content is success, 304 means already started
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotModified {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("start container failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	return nil
}

// StopContainer stops a container with graceful shutdown.
// It sends SIGTERM first and waits for the timeout before sending SIGKILL.
func (c *HTTPClient) StopContainer(ctx context.Context, containerID string, timeout time.Duration) error {
	timeoutSecs := int(timeout.Seconds())
	if timeoutSecs < 1 {
		timeoutSecs = 10 // default timeout
	}

	url := fmt.Sprintf("%s/containers/%s/stop?timeout=%d", c.baseURL(), containerID, timeoutSecs)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return fmt.Errorf("creating stop request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("stopping container: %w", err)
	}
	defer resp.Body.Close()

	// 204 No Content is success, 304 means already stopped
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotModified {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("stop container failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	return nil
}

// RemoveContainer removes a container by ID.
func (c *HTTPClient) RemoveContainer(ctx context.Context, containerID string, force bool) error {
	url := fmt.Sprintf("%s/containers/%s?force=%t", c.baseURL(), containerID, force)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return fmt.Errorf("creating remove request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("removing container: %w", err)
	}
	defer resp.Body.Close()

	// 200 OK or 204 No Content is success
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("remove container failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	return nil
}

// bytesReader wraps a byte slice for use with http requests.
type bytesReader struct {
	data []byte
	pos  int
}

func newBytesReader(data []byte) *bytesReader {
	return &bytesReader{data: data}
}

func (r *bytesReader) Read(p []byte) (n int, err error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n = copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}


// InspectContainer returns detailed information about a container.
func (c *HTTPClient) InspectContainer(ctx context.Context, containerID string) (*ContainerInfo, error) {
	url := fmt.Sprintf("%s/containers/%s/json", c.baseURL(), containerID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("creating inspect request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("inspecting container: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("container not found: %s", containerID)
	}

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("inspect container failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	var inspectResp struct {
		ID      string    `json:"Id"`
		Name    string    `json:"Name"`
		Created time.Time `json:"Created"`
		Image   string    `json:"Image"`
		State   struct {
			Status   string `json:"Status"`
			ExitCode int    `json:"ExitCode"`
		} `json:"State"`
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
		NetworkSettings struct {
			Ports map[string][]struct {
				HostIP   string `json:"HostIp"`
				HostPort string `json:"HostPort"`
			} `json:"Ports"`
		} `json:"NetworkSettings"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&inspectResp); err != nil {
		return nil, fmt.Errorf("decoding inspect response: %w", err)
	}

	// Parse port mappings from NetworkSettings
	portMappings := []models.PortMapping{}
	for containerPort, bindings := range inspectResp.NetworkSettings.Ports {
		if len(bindings) > 0 {
			// Parse container port (format: "8080/tcp")
			parts := strings.Split(containerPort, "/")
			if len(parts) == 2 {
				containerPortNum, err := strconv.Atoi(parts[0])
				if err == nil {
					hostPort, err := strconv.Atoi(bindings[0].HostPort)
					if err == nil {
						portMappings = append(portMappings, models.PortMapping{
							ContainerPort: containerPortNum,
							HostPort:       hostPort,
							Protocol:       parts[1],
						})
					}
				}
			}
		}
	}

	return &ContainerInfo{
		ID:           inspectResp.ID,
		Name:         inspectResp.Name,
		Image:        inspectResp.Image,
		State:        inspectResp.State.Status,
		Status:       inspectResp.State.Status,
		Created:      inspectResp.Created,
		Labels:       inspectResp.Config.Labels,
		PortMappings: portMappings,
		ExitCode:     inspectResp.State.ExitCode,
	}, nil
}

// ListContainers returns a list of containers matching the given filters.
func (c *HTTPClient) ListContainers(ctx context.Context, filters map[string]string) ([]*ContainerInfo, error) {
	url := fmt.Sprintf("%s/containers/json?all=true", c.baseURL())

	// Add filters as query parameters
	// Podman expects filters in format: {"key": ["value1", "value2"]}
	if len(filters) > 0 {
		podmanFilters := make(map[string][]string)
		for k, v := range filters {
			podmanFilters[k] = []string{v}
		}
		filterJSON, err := json.Marshal(podmanFilters)
		if err != nil {
			return nil, fmt.Errorf("marshaling filters: %w", err)
		}
		url = fmt.Sprintf("%s&filters=%s", url, string(filterJSON))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("creating list request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("list containers failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	var listResp []struct {
		ID      string            `json:"Id"`
		Names   []string          `json:"Names"`
		Image   string            `json:"Image"`
		State   string            `json:"State"`
		Status  string            `json:"Status"`
		Created json.RawMessage   `json:"Created"` // Can be int64 or string
		Labels  map[string]string `json:"Labels"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&listResp); err != nil {
		return nil, fmt.Errorf("decoding list response: %w", err)
	}

	containers := make([]*ContainerInfo, 0, len(listResp))
	for _, cont := range listResp {
		name := ""
		if len(cont.Names) > 0 {
			name = cont.Names[0]
		}

		// Parse Created field - can be int64 (Unix timestamp) or string (ISO format)
		var created time.Time
		if len(cont.Created) > 0 {
			// Try parsing as int64 first
			var timestamp int64
			if err := json.Unmarshal(cont.Created, &timestamp); err == nil {
				created = time.Unix(timestamp, 0)
			} else {
				// Try parsing as string (ISO format)
				var timeStr string
				if err := json.Unmarshal(cont.Created, &timeStr); err == nil {
					if t, err := time.Parse(time.RFC3339Nano, timeStr); err == nil {
						created = t
					} else if t, err := time.Parse(time.RFC3339, timeStr); err == nil {
						created = t
					}
				}
			}
		}

		containers = append(containers, &ContainerInfo{
			ID:      cont.ID,
			Name:    name,
			Image:   cont.Image,
			State:   cont.State,
			Status:  cont.Status,
			Created: created,
			Labels:  cont.Labels,
		})
	}

	return containers, nil
}


// PullImage pulls a container image from a registry.
func (c *HTTPClient) PullImage(ctx context.Context, imageRef string) error {
	url := fmt.Sprintf("%s/images/pull?reference=%s", c.baseURL(), imageRef)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return fmt.Errorf("creating pull request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("pulling image: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("pull image failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	// Read and discard the response body (streaming progress)
	// The pull is complete when we reach EOF
	_, err = io.Copy(io.Discard, resp.Body)
	if err != nil {
		return fmt.Errorf("reading pull response: %w", err)
	}

	return nil
}

// GetLogs retrieves logs from a container.
func (c *HTTPClient) GetLogs(ctx context.Context, containerID string, opts LogOptions) (io.ReadCloser, error) {
	url := fmt.Sprintf("%s/containers/%s/logs?stdout=true&stderr=true", c.baseURL(), containerID)

	if opts.Follow {
		url = fmt.Sprintf("%s&follow=true", url)
	}

	if opts.Tail > 0 {
		url = fmt.Sprintf("%s&tail=%d", url, opts.Tail)
	}

	if !opts.Since.IsZero() {
		url = fmt.Sprintf("%s&since=%d", url, opts.Since.Unix())
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("creating logs request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("getting logs: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, fmt.Errorf("get logs failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	return resp.Body, nil
}

// ContainerNameFromDeploymentID generates a unique container name from a deployment ID.
// This ensures container names are unique and traceable back to their deployment.
func ContainerNameFromDeploymentID(deploymentID string) string {
	return fmt.Sprintf("narvana-%s", deploymentID)
}

// DeploymentIDFromContainerName extracts the deployment ID from a container name.
// Returns empty string if the name doesn't match the expected format.
func DeploymentIDFromContainerName(containerName string) string {
	const prefix = "narvana-"
	if len(containerName) > len(prefix) && containerName[:len(prefix)] == prefix {
		return containerName[len(prefix):]
	}
	return ""
}
