// Package api provides the gRPC server implementation for the node agent.
package api

import (
	"context"
	"errors"
	"fmt"
	"sync"

	pb "github.com/narvanalabs/node-agent/api/proto"
	"github.com/narvanalabs/node-agent/internal/deployment"
	"github.com/narvanalabs/node-agent/internal/logs"
	"github.com/narvanalabs/node-agent/internal/models"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Common validation errors.
var (
	ErrEmptyDeploymentID = errors.New("deployment_id is required")
	ErrEmptyArtifact     = errors.New("artifact is required")
	ErrInvalidBuildType  = errors.New("build_type must be 'oci' or 'pure-nix'")
)

// AgentServer implements the AgentService gRPC interface.
type AgentServer struct {
	pb.UnimplementedAgentServiceServer
	deploymentMgr deployment.Manager
	logStreamer   logs.Streamer
	shutdownCh    chan struct{}
	shuttingDown  bool
	mu            sync.RWMutex
}

// NewAgentServer creates a new AgentServer instance.
func NewAgentServer(deploymentMgr deployment.Manager, logStreamer logs.Streamer) *AgentServer {
	return &AgentServer{
		deploymentMgr: deploymentMgr,
		logStreamer:   logStreamer,
		shutdownCh:    make(chan struct{}),
	}
}

// Shutdown initiates graceful shutdown of the server.
func (s *AgentServer) Shutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.shuttingDown {
		s.shuttingDown = true
		close(s.shutdownCh)
	}
}

// IsShuttingDown returns true if the server is shutting down.
func (s *AgentServer) IsShuttingDown() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.shuttingDown
}


// ValidateDeployRequest validates a deploy request and returns an error if invalid.
// This function is exported for property-based testing.
func ValidateDeployRequest(req *pb.DeployRequest) error {
	if req == nil {
		return ErrEmptyDeploymentID
	}
	if req.DeploymentId == "" {
		return ErrEmptyDeploymentID
	}
	if req.Artifact == "" {
		return ErrEmptyArtifact
	}
	if req.BuildType != "oci" && req.BuildType != "pure-nix" {
		return ErrInvalidBuildType
	}
	return nil
}

// Deploy handles deployment requests from the control plane.
// It validates the request parameters and delegates to the DeploymentManager.
func (s *AgentServer) Deploy(ctx context.Context, req *pb.DeployRequest) (*pb.DeployResponse, error) {
	// Check if shutting down
	if s.IsShuttingDown() {
		return nil, status.Error(codes.Unavailable, "server is shutting down")
	}

	// Validate request
	if err := ValidateDeployRequest(req); err != nil {
		return &pb.DeployResponse{
			Success: false,
			Message: err.Error(),
		}, status.Error(codes.InvalidArgument, err.Error())
	}

	// Convert proto request to internal model
	deployReq := protoToDeployRequest(req)

	// Delegate to deployment manager
	if err := s.deploymentMgr.Deploy(ctx, deployReq); err != nil {
		// Map internal errors to gRPC status codes
		code := codes.Internal
		switch {
		case errors.Is(err, deployment.ErrInvalidDeploymentID):
			code = codes.InvalidArgument
		case errors.Is(err, deployment.ErrInvalidArtifact):
			code = codes.InvalidArgument
		case errors.Is(err, deployment.ErrInvalidBuildType):
			code = codes.InvalidArgument
		case errors.Is(err, deployment.ErrShuttingDown):
			code = codes.Unavailable
		case errors.Is(err, deployment.ErrCapacityExhausted):
			// Return RESOURCE_EXHAUSTED when at capacity (Requirement 14.2, 14.3)
			code = codes.ResourceExhausted
		}
		return &pb.DeployResponse{
			Success: false,
			Message: err.Error(),
		}, status.Error(code, err.Error())
	}

	return &pb.DeployResponse{
		Success: true,
		Message: fmt.Sprintf("deployment %s initiated", req.DeploymentId),
	}, nil
}


// protoToDeployRequest converts a proto DeployRequest to an internal DeployRequest.
func protoToDeployRequest(req *pb.DeployRequest) *models.DeployRequest {
	deployReq := &models.DeployRequest{
		DeploymentID: req.DeploymentId,
		Artifact:     req.Artifact,
		BuildType:    models.BuildType(req.BuildType),
		Secrets:      req.Secrets,
	}

	// Convert runtime config if present
	if req.Config != nil {
		deployReq.Config = models.RuntimeConfig{
			ResourceTier: models.ResourceTier(req.Config.ResourceTier),
			EnvVars:      req.Config.EnvVars,
		}

		// Convert port mappings
		if len(req.Config.Ports) > 0 {
			deployReq.Config.Ports = make([]models.PortMapping, len(req.Config.Ports))
			for i, p := range req.Config.Ports {
				deployReq.Config.Ports[i] = models.PortMapping{
					ContainerPort: int(p.ContainerPort),
					Protocol:      p.Protocol,
				}
			}
		}

		// Convert health check config
		if req.Config.HealthCheck != nil {
			deployReq.Config.HealthCheck = &models.HealthCheckConfig{
				Path:            req.Config.HealthCheck.Path,
				Port:            int(req.Config.HealthCheck.Port),
				IntervalSeconds: int(req.Config.HealthCheck.IntervalSeconds),
				TimeoutSeconds:  int(req.Config.HealthCheck.TimeoutSeconds),
				Retries:         int(req.Config.HealthCheck.Retries),
			}
		}
	}

	return deployReq
}

// Stop handles stop requests from the control plane.
func (s *AgentServer) Stop(ctx context.Context, req *pb.StopRequest) (*pb.StopResponse, error) {
	// Check if shutting down
	if s.IsShuttingDown() {
		return nil, status.Error(codes.Unavailable, "server is shutting down")
	}

	// Validate request
	if req == nil || req.DeploymentId == "" {
		return &pb.StopResponse{
			Success: false,
			Message: "deployment_id is required",
		}, status.Error(codes.InvalidArgument, "deployment_id is required")
	}

	// Delegate to deployment manager
	if err := s.deploymentMgr.Stop(ctx, req.DeploymentId); err != nil {
		code := codes.Internal
		switch {
		case errors.Is(err, deployment.ErrDeploymentNotFound):
			code = codes.NotFound
		case errors.Is(err, deployment.ErrInvalidDeploymentID):
			code = codes.InvalidArgument
		}
		return &pb.StopResponse{
			Success: false,
			Message: err.Error(),
		}, status.Error(code, err.Error())
	}

	return &pb.StopResponse{
		Success: true,
		Message: fmt.Sprintf("deployment %s stopped", req.DeploymentId),
	}, nil
}


// GetStatus handles status requests from the control plane.
func (s *AgentServer) GetStatus(ctx context.Context, req *pb.GetStatusRequest) (*pb.GetStatusResponse, error) {
	// Validate request
	if req == nil || req.DeploymentId == "" {
		return nil, status.Error(codes.InvalidArgument, "deployment_id is required")
	}

	// Get status from deployment manager
	deployStatus, err := s.deploymentMgr.GetStatus(req.DeploymentId)
	if err != nil {
		code := codes.Internal
		switch {
		case errors.Is(err, deployment.ErrDeploymentNotFound):
			code = codes.NotFound
		case errors.Is(err, deployment.ErrInvalidDeploymentID):
			code = codes.InvalidArgument
		}
		return nil, status.Error(code, err.Error())
	}

	// Convert to proto response
	return &pb.GetStatusResponse{
		DeploymentId: deployStatus.DeploymentID,
		Status:       string(deployStatus.Status),
		Message:      deployStatus.Message,
		StartedAt:    deployStatus.StartedAt.Unix(),
		UpdatedAt:    deployStatus.UpdatedAt.Unix(),
	}, nil
}

// StreamLogs streams log entries from a deployment.
func (s *AgentServer) StreamLogs(req *pb.StreamLogsRequest, stream pb.AgentService_StreamLogsServer) error {
	// Validate request
	if req == nil || req.DeploymentId == "" {
		return status.Error(codes.InvalidArgument, "deployment_id is required")
	}

	// Create stream options
	opts := logs.StreamOptions{
		Follow:    req.Follow,
		TailLines: int(req.TailLines),
	}

	// Get log stream from streamer
	ctx := stream.Context()
	logCh, err := s.logStreamer.Stream(ctx, req.DeploymentId, opts)
	if err != nil {
		return status.Error(codes.NotFound, err.Error())
	}

	// Stream log entries to client
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.shutdownCh:
			return status.Error(codes.Unavailable, "server is shutting down")
		case entry, ok := <-logCh:
			if !ok {
				// Channel closed, stream complete
				return nil
			}

			// Convert to proto and send
			protoEntry := &pb.LogEntry{
				DeploymentId: entry.DeploymentID,
				Source:       entry.Source,
				Level:        entry.Level,
				Message:      entry.Message,
				Timestamp:    entry.Timestamp.UnixNano(),
			}

			if err := stream.Send(protoEntry); err != nil {
				return err
			}
		}
	}
}
