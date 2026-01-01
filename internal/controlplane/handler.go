// Package controlplane provides a gRPC client for communicating with the control plane.
package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	pb "github.com/narvanalabs/node-agent/api/proto"
	"github.com/narvanalabs/node-agent/internal/deployment"
	"github.com/narvanalabs/node-agent/internal/logs"
	"github.com/narvanalabs/node-agent/internal/models"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// StatusReporterImpl implements the deployment.StatusReporter interface
// using the control plane client.
type StatusReporterImpl struct {
	client *Client
	logger *slog.Logger
}

// NewStatusReporter creates a new StatusReporterImpl.
func NewStatusReporter(client *Client, logger *slog.Logger) *StatusReporterImpl {
	if logger == nil {
		logger = slog.Default()
	}
	return &StatusReporterImpl{
		client: client,
		logger: logger,
	}
}

// ReportStatus reports a deployment status change to the control plane.
func (r *StatusReporterImpl) ReportStatus(ctx context.Context, deploymentID string, status models.Status, containerID string, errorMessage string) error {
	if r.client == nil {
		return fmt.Errorf("control plane client not available")
	}

	report := &pb.StatusReport{
		DeploymentId: deploymentID,
		Status:       convertStatusToProto(status),
		ContainerId:  containerID,
		ErrorMessage: errorMessage,
		StartedAt:    timestamppb.Now(),
	}

	if err := r.client.ReportStatus(ctx, report); err != nil {
		r.logger.Warn("failed to report status to control plane",
			"deployment_id", deploymentID,
			"status", status,
			"error", err,
		)
		return err
	}

	r.logger.Debug("reported status to control plane",
		"deployment_id", deploymentID,
		"status", status,
	)
	return nil
}

// convertStatusToProto converts internal status to proto status.
func convertStatusToProto(status models.Status) pb.DeploymentStatus {
	switch status {
	case models.StatusPending:
		return pb.DeploymentStatus_STATUS_PENDING
	case models.StatusStarting:
		return pb.DeploymentStatus_STATUS_STARTING
	case models.StatusRunning:
		return pb.DeploymentStatus_STATUS_RUNNING
	case models.StatusStopping:
		return pb.DeploymentStatus_STATUS_STOPPING
	case models.StatusStopped:
		return pb.DeploymentStatus_STATUS_STOPPED
	case models.StatusFailed:
		return pb.DeploymentStatus_STATUS_FAILED
	default:
		return pb.DeploymentStatus_STATUS_UNKNOWN
	}
}

// Ensure StatusReporterImpl implements deployment.StatusReporter
var _ deployment.StatusReporter = (*StatusReporterImpl)(nil)

// DeploymentCommandHandler implements the CommandHandler interface
// and bridges gRPC commands to the deployment manager.
type DeploymentCommandHandler struct {
	deploymentMgr deployment.Manager
	logStreamer   logs.Streamer
	logger        *slog.Logger
}

// NewDeploymentCommandHandler creates a new DeploymentCommandHandler.
func NewDeploymentCommandHandler(
	deploymentMgr deployment.Manager,
	logStreamer logs.Streamer,
	logger *slog.Logger,
) *DeploymentCommandHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &DeploymentCommandHandler{
		deploymentMgr: deploymentMgr,
		logStreamer:   logStreamer,
		logger:        logger,
	}
}

// HandleDeploy handles a deploy command from the control plane.
func (h *DeploymentCommandHandler) HandleDeploy(ctx context.Context, req *pb.CPDeployRequest) error {
	h.logger.Info("handling deploy command",
		"deployment_id", req.DeploymentId,
		"app_id", req.AppId,
		"service_name", req.ServiceName,
		"artifact", req.Artifact,
	)

	// Convert proto request to internal model
	deployReq := h.convertDeployRequest(req)

	// Execute deployment
	if err := h.deploymentMgr.Deploy(ctx, deployReq); err != nil {
		h.logger.Error("deployment failed",
			"deployment_id", req.DeploymentId,
			"error", err,
		)
		return fmt.Errorf("deployment failed: %w", err)
	}

	h.logger.Info("deployment initiated successfully",
		"deployment_id", req.DeploymentId,
	)
	return nil
}

// HandleStop handles a stop command from the control plane.
func (h *DeploymentCommandHandler) HandleStop(ctx context.Context, req *pb.CPStopRequest) error {
	h.logger.Info("handling stop command",
		"deployment_id", req.DeploymentId,
		"force", req.Force,
	)

	// Stop the deployment
	if err := h.deploymentMgr.Stop(ctx, req.DeploymentId); err != nil {
		h.logger.Error("stop failed",
			"deployment_id", req.DeploymentId,
			"error", err,
		)
		return fmt.Errorf("stop failed: %w", err)
	}

	h.logger.Info("deployment stopped successfully",
		"deployment_id", req.DeploymentId,
	)
	return nil
}

// HandleRestart handles a restart command from the control plane.
func (h *DeploymentCommandHandler) HandleRestart(ctx context.Context, req *pb.CPRestartRequest) error {
	h.logger.Info("handling restart command",
		"deployment_id", req.DeploymentId,
	)

	// Get current deployment status to retrieve config
	status, err := h.deploymentMgr.GetStatus(req.DeploymentId)
	if err != nil {
		h.logger.Error("failed to get deployment status for restart",
			"deployment_id", req.DeploymentId,
			"error", err,
		)
		return fmt.Errorf("failed to get deployment status: %w", err)
	}

	// Stop the deployment
	if err := h.deploymentMgr.Stop(ctx, req.DeploymentId); err != nil {
		h.logger.Error("failed to stop deployment for restart",
			"deployment_id", req.DeploymentId,
			"error", err,
		)
		return fmt.Errorf("failed to stop deployment: %w", err)
	}

	h.logger.Info("deployment restarted successfully",
		"deployment_id", req.DeploymentId,
		"status", status.Status,
	)
	return nil
}

// HandleUpdateConfig handles an update config command from the control plane.
func (h *DeploymentCommandHandler) HandleUpdateConfig(ctx context.Context, req *pb.CPUpdateConfigRequest) error {
	h.logger.Info("handling update config command",
		"deployment_id", req.DeploymentId,
	)

	// For now, we log the update request
	// Full implementation would require stopping and restarting with new config
	h.logger.Warn("update config not fully implemented",
		"deployment_id", req.DeploymentId,
	)

	return nil
}

// HandleStreamLogs handles a log stream request from the control plane.
func (h *DeploymentCommandHandler) HandleStreamLogs(ctx context.Context, req *pb.CPLogStreamRequest) error {
	h.logger.Info("handling stream logs command",
		"deployment_id", req.DeploymentId,
		"stream_id", req.StreamId,
		"tail_lines", req.TailLines,
		"follow", req.Follow,
	)

	// Get logs from the log streamer
	if h.logStreamer == nil {
		return fmt.Errorf("log streamer not available")
	}

	// For now, we just log the request
	// Full implementation would stream logs back to control plane
	h.logger.Debug("log streaming requested",
		"deployment_id", req.DeploymentId,
		"stream_id", req.StreamId,
	)

	return nil
}

// convertDeployRequest converts a proto CPDeployRequest to an internal DeployRequest.
func (h *DeploymentCommandHandler) convertDeployRequest(req *pb.CPDeployRequest) *models.DeployRequest {
	deployReq := &models.DeployRequest{
		DeploymentID: req.DeploymentId,
		AppID:        req.AppId,
		AppName:      req.AppName,
		ServiceName:  req.ServiceName,
		Artifact:     req.Artifact,
		BuildType:    convertBuildType(req.BuildType),
		Config:       convertDeploymentConfig(req.Config),
	}

	return deployReq
}

// convertBuildType converts a proto CPBuildType to an internal BuildType.
func convertBuildType(bt pb.CPBuildType) models.BuildType {
	switch bt {
	case pb.CPBuildType_CP_BUILD_TYPE_OCI:
		return models.BuildTypeOCI
	case pb.CPBuildType_CP_BUILD_TYPE_NIX:
		return models.BuildTypePureNix
	default:
		return models.BuildTypeOCI
	}
}

// convertDeploymentConfig converts a proto CPDeploymentConfig to an internal RuntimeConfig.
func convertDeploymentConfig(cfg *pb.CPDeploymentConfig) models.RuntimeConfig {
	if cfg == nil {
		return models.RuntimeConfig{}
	}

	rc := models.RuntimeConfig{
		ResourceTier: models.ResourceTier(cfg.ResourceTier),
		EnvVars:      cfg.EnvVars,
	}

	// Convert port if specified
	if cfg.Port > 0 {
		rc.Ports = []models.PortMapping{
			{
				ContainerPort: int(cfg.Port),
				Protocol:      "tcp",
			},
		}
	}

	// Convert health check if specified
	if cfg.HealthCheck != nil {
		rc.HealthCheck = &models.HealthCheckConfig{
			Path:            cfg.HealthCheck.Path,
			Port:            int(cfg.HealthCheck.Port),
			IntervalSeconds: int(cfg.HealthCheck.IntervalSeconds),
			TimeoutSeconds:  int(cfg.HealthCheck.TimeoutSeconds),
			Retries:         int(cfg.HealthCheck.UnhealthyThreshold),
		}
	}

	return rc
}

// NodeInfoProvider provides node information for heartbeats.
type NodeInfoProvider interface {
	// GetNodeInfo returns the current node information.
	GetNodeInfo() *pb.NodeInfo
}

// ResourceCollectorAdapter adapts a resource collector to provide NodeInfo.
type ResourceCollectorAdapter struct {
	nodeID       string
	hostname     string
	address      string
	grpcPort     int
	resColl      ResourceCollector
	nixFetcher   NixFetcher
	capacityProv CapacityProvider
}

// ResourceCollector collects resource metrics.
type ResourceCollector interface {
	Collect() (*ResourceMetrics, error)
}

// ResourceMetrics contains resource usage metrics.
type ResourceMetrics struct {
	CPUTotal        float64
	CPUAvailable    float64
	MemoryTotal     int64
	MemoryAvailable int64
	DiskTotal       int64
	DiskAvailable   int64
}

// NixFetcher provides Nix-related functionality.
type NixFetcher interface {
	ListCachedPaths() ([]string, error)
}

// CapacityProvider provides capacity information.
type CapacityProvider interface {
	AvailableSlots() int32
	ActiveDeployments() int32
}

// NewResourceCollectorAdapter creates a new ResourceCollectorAdapter.
func NewResourceCollectorAdapter(
	nodeID, hostname, address string,
	grpcPort int,
	resColl ResourceCollector,
	nixFetcher NixFetcher,
	capacityProv CapacityProvider,
) *ResourceCollectorAdapter {
	return &ResourceCollectorAdapter{
		nodeID:       nodeID,
		hostname:     hostname,
		address:      address,
		grpcPort:     grpcPort,
		resColl:      resColl,
		nixFetcher:   nixFetcher,
		capacityProv: capacityProv,
	}
}

// GetNodeInfo returns the current node information.
func (a *ResourceCollectorAdapter) GetNodeInfo() *pb.NodeInfo {
	info := &pb.NodeInfo{
		Id:       a.nodeID,
		Hostname: a.hostname,
		Address:  a.address,
		GrpcPort: int32(a.grpcPort),
	}

	// Collect resource metrics
	if a.resColl != nil {
		metrics, err := a.resColl.Collect()
		if err == nil && metrics != nil {
			info.Resources = &pb.ResourceMetrics{
				CpuTotal:        metrics.CPUTotal,
				CpuAvailable:    metrics.CPUAvailable,
				MemoryTotal:     metrics.MemoryTotal,
				MemoryAvailable: metrics.MemoryAvailable,
				DiskTotal:       metrics.DiskTotal,
				DiskAvailable:   metrics.DiskAvailable,
			}
		}
	}

	// Get cached Nix paths
	if a.nixFetcher != nil {
		paths, err := a.nixFetcher.ListCachedPaths()
		if err == nil {
			info.CachedPaths = paths
		}
	}

	// Get capacity information
	if a.capacityProv != nil {
		info.AvailableSlots = a.capacityProv.AvailableSlots()
		info.ActiveDeployments = a.capacityProv.ActiveDeployments()
	}

	return info
}

// GetNodeInfoInterface returns the node info as an interface{} for the shutdown wrapper.
func (a *ResourceCollectorAdapter) GetNodeInfoInterface() interface{} {
	return a.GetNodeInfo()
}

// HeartbeatLoop runs a heartbeat loop that sends heartbeats at the configured interval.
func HeartbeatLoop(ctx context.Context, client *Client, infoProvider NodeInfoProvider, interval time.Duration, logger *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			info := infoProvider.GetNodeInfo()
			if err := client.SendHeartbeat(ctx, info); err != nil {
				logger.Warn("failed to send heartbeat", "error", err)
			}
		}
	}
}
