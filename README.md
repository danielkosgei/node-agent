# Narvana Node Agent

The node agent runs on each deployment node, managing containers and reporting status to the control plane.

## Development Setup

### Prerequisites
- [Nix](https://nixos.org/download.html) with flakes enabled
- Podman running (rootless or root mode)

### Quick Start

```bash
# Enter the development shell
nix develop

# Start the agent (connects to local control plane)
make dev
```

### Configuration

Set environment variables before running:

```bash
export NODE_ID="my-node"
export CONTROL_PLANE_ADDR="localhost:9090"
make dev
```

### Available Commands

```bash
make help      # Show all commands
make dev       # Run agent
make build     # Build binary
make test      # Run tests
make proto     # Regenerate protobuf code
```

## Production Deployment

### Using systemd

1. Build the binary:
   ```bash
   make build
   ```

2. Copy binary to `/opt/narvana/node-agent/bin/`

3. Copy and configure environment:
   ```bash
   sudo cp deploy/node-agent.env.example /etc/narvana/node-agent.env
   sudo chmod 600 /etc/narvana/node-agent.env
   # Edit with your production values
   ```

4. Install systemd service:
   ```bash
   sudo cp deploy/narvana-agent.service /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl enable narvana-agent
   sudo systemctl start narvana-agent
   ```

### Environment Variables

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `NODE_ID` | Yes | - | Unique node identifier |
| `CONTROL_PLANE_ADDR` | Yes | - | Control plane gRPC address |
| `GRPC_PORT` | No | 50051 | Agent gRPC port |
| `PODMAN_SOCKET` | No | auto-detect | Podman socket path |

See `deploy/node-agent.env.example` for all options.

## Architecture

```
┌─────────────────────────────────────────────────────────┐
│                      Node Agent                         │
├─────────────────────┬───────────────────────────────────┤
│  Deployment Manager │      Heartbeat Manager            │
│  (container ops)    │   (reports to control plane)      │
├─────────────────────┼───────────────────────────────────┤
│   Health Checker    │      Resource Collector           │
│  (monitors apps)    │    (CPU, memory, disk)            │
├─────────────────────┴───────────────────────────────────┤
│                       Podman                            │
│                  (container runtime)                    │
└─────────────────────────────────────────────────────────┘
```
