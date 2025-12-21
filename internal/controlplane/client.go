// Package controlplane provides a gRPC client for communicating with the control plane.
package controlplane

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"math"
	"math/rand"
	"os"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/narvanalabs/node-agent/api/proto"
)

// Config holds configuration for the ControlPlaneClient.
type Config struct {
	// ControlPlaneAddr is the address of the control plane gRPC server.
	ControlPlaneAddr string
	// AuthToken is the authentication token for the node.
	AuthToken string
	// TLSCertFile is the path to the TLS CA certificate file (optional).
	TLSCertFile string
	// TLSEnabled enables TLS for the connection.
	TLSEnabled bool
	// HeartbeatInterval is the interval between heartbeats.
	HeartbeatInterval time.Duration

	// Reconnection settings
	// InitialBackoff is the initial backoff duration for reconnection.
	InitialBackoff time.Duration
	// MaxBackoff is the maximum backoff duration for reconnection.
	MaxBackoff time.Duration
	// BackoffMultiplier is the multiplier for exponential backoff.
	BackoffMultiplier float64
	// BackoffJitter is the jitter percentage (0.0-1.0) for backoff.
	BackoffJitter float64

	// Keepalive settings
	// KeepaliveTime is the interval for keepalive pings.
	KeepaliveTime time.Duration
	// KeepaliveTimeout is the timeout for keepalive pings.
	KeepaliveTimeout time.Duration
}

// DefaultConfig returns a Config with default values.
func DefaultConfig() *Config {
	return &Config{
		HeartbeatInterval: 10 * time.Second,
		InitialBackoff:    1 * time.Second,
		MaxBackoff:        60 * time.Second,
		BackoffMultiplier: 2.0,
		BackoffJitter:     0.2,
		KeepaliveTime:     30 * time.Second,
		KeepaliveTimeout:  10 * time.Second,
	}
}


// CommandHandler defines the interface for handling deployment commands.
type CommandHandler interface {
	// HandleDeploy handles a deploy command.
	HandleDeploy(ctx context.Context, req *pb.CPDeployRequest) error
	// HandleStop handles a stop command.
	HandleStop(ctx context.Context, req *pb.CPStopRequest) error
	// HandleRestart handles a restart command.
	HandleRestart(ctx context.Context, req *pb.CPRestartRequest) error
	// HandleUpdateConfig handles an update config command.
	HandleUpdateConfig(ctx context.Context, req *pb.CPUpdateConfigRequest) error
	// HandleStreamLogs handles a log stream request.
	HandleStreamLogs(ctx context.Context, req *pb.CPLogStreamRequest) error
}

// Client is a gRPC client for communicating with the control plane.
type Client struct {
	config  *Config
	logger  *slog.Logger
	handler CommandHandler

	conn   *grpc.ClientConn
	client pb.ControlPlaneServiceClient

	nodeID     string
	nodeConfig *pb.NodeConfig

	mu          sync.RWMutex
	connected   bool
	registered  bool
	reconnectMu sync.Mutex

	// For graceful shutdown
	stopCh     chan struct{}
	doneCh     chan struct{}
	running    bool
	runMu      sync.Mutex
	draining   bool
	drainingMu sync.RWMutex
}

// NewClient creates a new ControlPlaneClient.
func NewClient(cfg *Config, handler CommandHandler, logger *slog.Logger) (*Client, error) {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	if cfg.ControlPlaneAddr == "" {
		return nil, fmt.Errorf("control plane address is required")
	}
	if logger == nil {
		logger = slog.Default()
	}

	// Apply defaults for missing values
	if cfg.InitialBackoff == 0 {
		cfg.InitialBackoff = 1 * time.Second
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = 60 * time.Second
	}
	if cfg.BackoffMultiplier == 0 {
		cfg.BackoffMultiplier = 2.0
	}
	if cfg.BackoffJitter == 0 {
		cfg.BackoffJitter = 0.2
	}
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = 10 * time.Second
	}
	if cfg.KeepaliveTime == 0 {
		cfg.KeepaliveTime = 30 * time.Second
	}
	if cfg.KeepaliveTimeout == 0 {
		cfg.KeepaliveTimeout = 10 * time.Second
	}

	return &Client{
		config:  cfg,
		logger:  logger,
		handler: handler,
	}, nil
}

// Connect establishes a connection to the control plane with exponential backoff.
func (c *Client) Connect(ctx context.Context) error {
	c.reconnectMu.Lock()
	defer c.reconnectMu.Unlock()

	// If already connected, return
	c.mu.RLock()
	if c.connected && c.conn != nil {
		c.mu.RUnlock()
		return nil
	}
	c.mu.RUnlock()

	return c.connectWithBackoff(ctx)
}


// connectWithBackoff attempts to connect with exponential backoff and jitter.
func (c *Client) connectWithBackoff(ctx context.Context) error {
	attempt := 0

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		err := c.dial(ctx)
		if err == nil {
			c.mu.Lock()
			c.connected = true
			c.mu.Unlock()
			c.logger.Info("connected to control plane", "addr", c.config.ControlPlaneAddr)
			return nil
		}

		backoff := c.CalculateBackoff(attempt)
		c.logger.Warn("failed to connect to control plane, retrying",
			"error", err,
			"attempt", attempt+1,
			"backoff", backoff,
		)

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}

		attempt++
	}
}

// dial creates the gRPC connection.
func (c *Client) dial(ctx context.Context) error {
	opts := []grpc.DialOption{
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                c.config.KeepaliveTime,
			Timeout:             c.config.KeepaliveTimeout,
			PermitWithoutStream: true,
		}),
	}

	// Configure TLS
	if c.config.TLSEnabled {
		tlsConfig, err := c.buildTLSConfig()
		if err != nil {
			return fmt.Errorf("failed to build TLS config: %w", err)
		}
		opts = append(opts, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	} else {
		opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}

	conn, err := grpc.NewClient(c.config.ControlPlaneAddr, opts...)
	if err != nil {
		return fmt.Errorf("failed to create gRPC client: %w", err)
	}

	c.mu.Lock()
	c.conn = conn
	c.client = pb.NewControlPlaneServiceClient(conn)
	c.mu.Unlock()

	return nil
}

// buildTLSConfig builds the TLS configuration.
func (c *Client) buildTLSConfig() (*tls.Config, error) {
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}

	if c.config.TLSCertFile != "" {
		caCert, err := os.ReadFile(c.config.TLSCertFile)
		if err != nil {
			return nil, fmt.Errorf("failed to read CA cert: %w", err)
		}

		certPool := x509.NewCertPool()
		if !certPool.AppendCertsFromPEM(caCert) {
			return nil, fmt.Errorf("failed to append CA cert")
		}
		tlsConfig.RootCAs = certPool
	}

	return tlsConfig, nil
}

// CalculateBackoff calculates the backoff duration for a given attempt.
// It uses exponential backoff with jitter: backoff = min(maxBackoff, initialBackoff * multiplier^attempt) * (1 ± jitter)
func (c *Client) CalculateBackoff(attempt int) time.Duration {
	// Calculate base backoff with exponential growth
	backoff := float64(c.config.InitialBackoff) * math.Pow(c.config.BackoffMultiplier, float64(attempt))

	// Cap at max backoff
	if backoff > float64(c.config.MaxBackoff) {
		backoff = float64(c.config.MaxBackoff)
	}

	// Add jitter: ±jitter%
	// jitter range is [-jitter, +jitter], so we use (rand * 2 - 1) * jitter
	jitterFactor := 1.0 + (rand.Float64()*2-1)*c.config.BackoffJitter
	backoff = backoff * jitterFactor

	return time.Duration(backoff)
}

// Close closes the connection to the control plane.
func (c *Client) Close() error {
	c.runMu.Lock()
	if c.running {
		close(c.stopCh)
		c.runMu.Unlock()
		<-c.doneCh
	} else {
		c.runMu.Unlock()
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn != nil {
		err := c.conn.Close()
		c.conn = nil
		c.client = nil
		c.connected = false
		c.registered = false
		return err
	}
	return nil
}

// GracefulShutdown performs a graceful shutdown of the client.
// It sends a final draining heartbeat to notify the control plane,
// then closes the connection.
// Requirements: 15.4, 15.5
func (c *Client) GracefulShutdown(ctx context.Context, info *pb.NodeInfo) error {
	c.logger.Info("initiating graceful shutdown")

	// Set draining flag
	c.drainingMu.Lock()
	c.draining = true
	c.drainingMu.Unlock()

	// Send final draining heartbeat (Requirement 15.5)
	if err := c.SendHeartbeat(ctx, info); err != nil {
		c.logger.Warn("failed to send draining heartbeat", "error", err)
		// Continue with shutdown even if heartbeat fails
	} else {
		c.logger.Info("sent draining heartbeat to control plane")
	}

	// Close the connection
	return c.Close()
}

// GracefulShutdownInterface performs a graceful shutdown with an interface{} parameter.
// This is used by the shutdown coordinator wrapper.
func (c *Client) GracefulShutdownInterface(ctx context.Context, info interface{}) error {
	if info == nil {
		return c.GracefulShutdown(ctx, nil)
	}
	nodeInfo, ok := info.(*pb.NodeInfo)
	if !ok {
		c.logger.Warn("invalid node info type for graceful shutdown")
		return c.GracefulShutdown(ctx, nil)
	}
	return c.GracefulShutdown(ctx, nodeInfo)
}

// IsDraining returns whether the client is in draining mode.
func (c *Client) IsDraining() bool {
	c.drainingMu.RLock()
	defer c.drainingMu.RUnlock()
	return c.draining
}

// SetDraining sets the draining flag.
func (c *Client) SetDraining(draining bool) {
	c.drainingMu.Lock()
	defer c.drainingMu.Unlock()
	c.draining = draining
}


// withAuthToken adds the auth token to the context metadata.
func (c *Client) withAuthToken(ctx context.Context) context.Context {
	if c.config.AuthToken == "" {
		return ctx
	}
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.config.AuthToken)
}

// Register registers the node with the control plane.
func (c *Client) Register(ctx context.Context, info *pb.NodeInfo) (*pb.RegisterResponse, error) {
	c.mu.RLock()
	client := c.client
	c.mu.RUnlock()

	if client == nil {
		return nil, fmt.Errorf("not connected to control plane")
	}

	ctx = c.withAuthToken(ctx)

	req := &pb.RegisterRequest{
		NodeInfo:  info,
		AuthToken: c.config.AuthToken,
	}

	resp, err := client.Register(ctx, req)
	if err != nil {
		return nil, c.handleError(err, "Register")
	}

	if resp.Success {
		c.mu.Lock()
		c.nodeID = resp.NodeId
		c.nodeConfig = resp.Config
		c.registered = true
		c.mu.Unlock()

		c.logger.Info("registered with control plane",
			"node_id", resp.NodeId,
			"message", resp.Message,
		)
	}

	return resp, nil
}

// SendHeartbeat sends a heartbeat to the control plane.
func (c *Client) SendHeartbeat(ctx context.Context, info *pb.NodeInfo) error {
	c.mu.RLock()
	client := c.client
	nodeID := c.nodeID
	c.mu.RUnlock()

	if client == nil {
		return fmt.Errorf("not connected to control plane")
	}

	// Always use the registered node ID for heartbeats
	// The control plane may have assigned a different ID during registration
	if nodeID != "" {
		info.Id = nodeID
	}

	// Check if we're draining
	c.drainingMu.RLock()
	draining := c.draining
	c.drainingMu.RUnlock()

	ctx = c.withAuthToken(ctx)

	req := &pb.HeartbeatRequest{
		NodeId:    info.Id,
		NodeInfo:  info,
		Timestamp: timestamppb.Now(),
		Draining:  draining,
	}

	resp, err := client.Heartbeat(ctx, req)
	if err != nil {
		return c.handleError(err, "Heartbeat")
	}

	if !resp.Success {
		return fmt.Errorf("heartbeat rejected by control plane")
	}

	return nil
}

// ReportStatus reports a deployment status to the control plane.
func (c *Client) ReportStatus(ctx context.Context, report *pb.StatusReport) error {
	c.mu.RLock()
	client := c.client
	nodeID := c.nodeID
	c.mu.RUnlock()

	if client == nil {
		return fmt.Errorf("not connected to control plane")
	}

	// Use the registered node ID
	if report.NodeId == "" {
		report.NodeId = nodeID
	}

	ctx = c.withAuthToken(ctx)

	resp, err := client.ReportStatus(ctx, report)
	if err != nil {
		return c.handleError(err, "ReportStatus")
	}

	if !resp.Acknowledged {
		return fmt.Errorf("status report not acknowledged by control plane")
	}

	return nil
}

// PushLogs pushes log entries to the control plane.
func (c *Client) PushLogs(ctx context.Context, entries []*pb.CPLogEntry) error {
	c.mu.RLock()
	client := c.client
	c.mu.RUnlock()

	if client == nil {
		return fmt.Errorf("not connected to control plane")
	}

	ctx = c.withAuthToken(ctx)

	stream, err := client.PushLogs(ctx)
	if err != nil {
		return c.handleError(err, "PushLogs")
	}

	for _, entry := range entries {
		if err := stream.Send(entry); err != nil {
			return c.handleError(err, "PushLogs.Send")
		}
	}

	resp, err := stream.CloseAndRecv()
	if err != nil {
		return c.handleError(err, "PushLogs.CloseAndRecv")
	}

	c.logger.Debug("pushed logs to control plane", "entries_received", resp.EntriesReceived)
	return nil
}


// WatchCommands opens a persistent stream to watch for deployment commands.
// This method blocks and should be run in a goroutine.
func (c *Client) WatchCommands(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		err := c.watchCommandsLoop(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			c.logger.Warn("command stream error, reconnecting", "error", err)

			// Reconnect with backoff
			if err := c.reconnect(ctx); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			}
		}
	}
}

// watchCommandsLoop runs the command watching loop.
func (c *Client) watchCommandsLoop(ctx context.Context) error {
	c.mu.RLock()
	client := c.client
	nodeID := c.nodeID
	c.mu.RUnlock()

	if client == nil {
		return fmt.Errorf("not connected to control plane")
	}

	ctx = c.withAuthToken(ctx)

	req := &pb.WatchCommandsRequest{
		NodeId:    nodeID,
		AuthToken: c.config.AuthToken,
	}

	stream, err := client.WatchCommands(ctx, req)
	if err != nil {
		return c.handleError(err, "WatchCommands")
	}

	c.logger.Info("watching for commands from control plane")

	for {
		cmd, err := stream.Recv()
		if err != nil {
			return c.handleError(err, "WatchCommands.Recv")
		}

		c.logger.Info("received command",
			"command_id", cmd.CommandId,
			"type", cmd.Type.String(),
		)

		// Handle the command
		if err := c.handleCommand(ctx, cmd); err != nil {
			c.logger.Error("failed to handle command",
				"command_id", cmd.CommandId,
				"error", err,
			)
		}
	}
}

// handleCommand dispatches a command to the appropriate handler.
func (c *Client) handleCommand(ctx context.Context, cmd *pb.DeploymentCommand) error {
	if c.handler == nil {
		return fmt.Errorf("no command handler configured")
	}

	// Check deadline
	if cmd.Deadline != nil && cmd.Deadline.AsTime().Before(time.Now()) {
		c.logger.Warn("command deadline has passed, rejecting",
			"command_id", cmd.CommandId,
			"deadline", cmd.Deadline.AsTime(),
		)
		return fmt.Errorf("command deadline has passed")
	}

	switch cmd.Type {
	case pb.CommandType_COMMAND_DEPLOY:
		if deploy := cmd.GetDeploy(); deploy != nil {
			return c.handler.HandleDeploy(ctx, deploy)
		}
		return fmt.Errorf("deploy command missing deploy request")

	case pb.CommandType_COMMAND_STOP:
		if stop := cmd.GetStop(); stop != nil {
			return c.handler.HandleStop(ctx, stop)
		}
		return fmt.Errorf("stop command missing stop request")

	case pb.CommandType_COMMAND_RESTART:
		if restart := cmd.GetRestart(); restart != nil {
			return c.handler.HandleRestart(ctx, restart)
		}
		return fmt.Errorf("restart command missing restart request")

	case pb.CommandType_COMMAND_UPDATE_CONFIG:
		if update := cmd.GetUpdateConfig(); update != nil {
			return c.handler.HandleUpdateConfig(ctx, update)
		}
		return fmt.Errorf("update config command missing update request")

	case pb.CommandType_COMMAND_STREAM_LOGS:
		if streamLogs := cmd.GetStreamLogs(); streamLogs != nil {
			return c.handler.HandleStreamLogs(ctx, streamLogs)
		}
		return fmt.Errorf("stream logs command missing stream request")

	default:
		return fmt.Errorf("unknown command type: %v", cmd.Type)
	}
}

// reconnect attempts to reconnect to the control plane.
func (c *Client) reconnect(ctx context.Context) error {
	c.reconnectMu.Lock()
	defer c.reconnectMu.Unlock()

	// Close existing connection
	c.mu.Lock()
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
		c.client = nil
	}
	c.connected = false
	c.registered = false
	c.mu.Unlock()

	// Reconnect with backoff
	if err := c.connectWithBackoff(ctx); err != nil {
		return err
	}

	// Re-register after reconnect
	c.mu.RLock()
	nodeID := c.nodeID
	c.mu.RUnlock()

	info := &pb.NodeInfo{
		Id: nodeID,
	}

	_, err := c.Register(ctx, info)
	return err
}


// handleError handles gRPC errors and determines if they are retryable.
func (c *Client) handleError(err error, method string) error {
	if err == nil {
		return nil
	}

	st, ok := status.FromError(err)
	if !ok {
		return err
	}

	c.logger.Debug("gRPC error",
		"method", method,
		"code", st.Code().String(),
		"message", st.Message(),
	)

	return err
}

// IsRetryable returns true if the error is retryable.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}

	st, ok := status.FromError(err)
	if !ok {
		return false
	}

	switch st.Code() {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
		return true
	case codes.InvalidArgument, codes.NotFound, codes.AlreadyExists,
		codes.PermissionDenied, codes.Unauthenticated, codes.FailedPrecondition,
		codes.Aborted, codes.OutOfRange, codes.Unimplemented, codes.Internal,
		codes.DataLoss, codes.Canceled:
		return false
	default:
		return false
	}
}

// RetryWithBackoff retries an operation with exponential backoff.
func (c *Client) RetryWithBackoff(ctx context.Context, maxAttempts int, op func() error) error {
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := op()
		if err == nil {
			return nil
		}

		lastErr = err

		if !IsRetryable(err) {
			return err
		}

		if attempt < maxAttempts-1 {
			backoff := c.CalculateBackoff(attempt)
			c.logger.Debug("retrying operation",
				"attempt", attempt+1,
				"max_attempts", maxAttempts,
				"backoff", backoff,
				"error", err,
			)

			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
		}
	}

	return fmt.Errorf("max retry attempts (%d) exceeded: %w", maxAttempts, lastErr)
}

// IsConnected returns whether the client is connected to the control plane.
func (c *Client) IsConnected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.connected
}

// IsRegistered returns whether the node is registered with the control plane.
func (c *Client) IsRegistered() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.registered
}

// GetNodeID returns the registered node ID.
func (c *Client) GetNodeID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.nodeID
}

// GetNodeConfig returns the node configuration from the control plane.
func (c *Client) GetNodeConfig() *pb.NodeConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.nodeConfig
}

// Start starts the client's background operations (heartbeat loop and command watching).
func (c *Client) Start(ctx context.Context, info *pb.NodeInfo) error {
	c.runMu.Lock()
	if c.running {
		c.runMu.Unlock()
		return fmt.Errorf("client already running")
	}
	c.running = true
	c.stopCh = make(chan struct{})
	c.doneCh = make(chan struct{})
	c.runMu.Unlock()

	// Connect to control plane
	if err := c.Connect(ctx); err != nil {
		c.runMu.Lock()
		c.running = false
		c.runMu.Unlock()
		return fmt.Errorf("failed to connect: %w", err)
	}

	// Register with control plane
	if _, err := c.Register(ctx, info); err != nil {
		c.runMu.Lock()
		c.running = false
		c.runMu.Unlock()
		return fmt.Errorf("failed to register: %w", err)
	}

	// Start background goroutines
	go c.run(ctx, info)

	return nil
}

// run is the main loop that handles heartbeats and command watching.
func (c *Client) run(ctx context.Context, info *pb.NodeInfo) {
	defer close(c.doneCh)

	// Create a context that can be cancelled by stopCh
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		select {
		case <-c.stopCh:
			cancel()
		case <-runCtx.Done():
		}
	}()

	// Start command watcher in background
	go func() {
		if err := c.WatchCommands(runCtx); err != nil {
			if runCtx.Err() == nil {
				c.logger.Error("command watcher error", "error", err)
			}
		}
	}()

	// Start heartbeat loop
	c.heartbeatLoop(runCtx, info)
}

// heartbeatLoop sends heartbeats at the configured interval.
func (c *Client) heartbeatLoop(ctx context.Context, info *pb.NodeInfo) {
	ticker := time.NewTicker(c.config.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := c.SendHeartbeat(ctx, info); err != nil {
				c.logger.Warn("failed to send heartbeat", "error", err)

				// If heartbeat fails due to connection issues, try to reconnect
				if IsRetryable(err) {
					go func() {
						if err := c.reconnect(ctx); err != nil {
							c.logger.Error("failed to reconnect after heartbeat failure", "error", err)
						}
					}()
				}
			}
		}
	}
}
