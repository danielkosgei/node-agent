# Narvana Node Agent

[![Go Version](https://img.shields.io/badge/Go-1.24+-00ADD8?style=flat&logo=go)](https://go.dev/)
[![gRPC](https://img.shields.io/badge/gRPC-Protocol-244c5a?style=flat&logo=grpc)](https://grpc.io/)
[![Podman](https://img.shields.io/badge/Podman-Container_Runtime-892CA0?style=flat&logo=podman)](https://podman.io/)
[![Nix](https://img.shields.io/badge/Nix-Flakes-5277C3?style=flat&logo=nixos)](https://nixos.org/)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue?style=flat)](LICENSE)

A lightweight, high-performance node agent for managing containerized deployments on bare-metal and VM infrastructure. The agent runs on each deployment node, orchestrating containers via Podman and maintaining bidirectional communication with the Narvana control plane.

## Features

- **Dual Deployment Modes**: Deploy OCI container images or pure Nix closures
- **Source-Based Deployments**: Build directly from Git repositories, Nix flakes, or OCI registries
- **Automatic Health Checking**: HTTP-based health monitoring with configurable thresholds
- **Resource Management**: Tiered resource allocation (nano → xlarge) with CPU/memory limits
- **Graceful Lifecycle Management**: Proper shutdown handling, container restart policies, and state reconciliation
- **Real-time Log Streaming**: Capture and stream container logs to the control plane
- **Dynamic Routing**: Automatic service routing via Caddy integration
- **Binary Cache Integration**: Fetch Nix closures from Attic with signature verification

## Architecture

```mermaid
flowchart TB
    subgraph NodeAgent["Node Agent Process"]
        direction TB
        
        subgraph API["API Layer"]
            GRPC["gRPC Server<br/>(Agent API)"]
            CPC["Control Plane Client"]
        end
        
        subgraph Core["Core Services"]
            DM["Deployment Manager"]
            HB["Heartbeat Manager"]
            HC["Health Checker"]
            LS["Log Streamer"]
            RC["Resource Collector"]
            SS["State Store"]
        end
        
        subgraph Infra["Infrastructure Layer"]
            PC["Podman Client"]
            NF["Nix/Attic Fetcher"]
            CR["Caddy Router"]
        end
        
        GRPC --> DM
        CPC --> HB
        CPC --> DM
        DM --> PC
        DM --> NF
        DM --> HC
        DM --> LS
        DM --> SS
        DM --> CR
        HB --> RC
    end
    
    subgraph External["External Services"]
        CP["Control Plane"]
        PS["Podman Socket"]
        AC["Attic Cache"]
        CA["Caddy Server"]
    end
    
    CPC <--> CP
    PC <--> PS
    NF <--> AC
    CR <--> CA
```

## Deployment Flow

```mermaid
sequenceDiagram
    participant CP as Control Plane
    participant Agent as Node Agent
    participant DM as Deployment Manager
    participant Podman as Podman
    participant HC as Health Checker

    CP->>Agent: Deploy Request
    Agent->>DM: Validate & Deploy
    
    alt OCI Mode
        DM->>Podman: Pull Image
        Podman-->>DM: Image Ready
    else Pure Nix Mode
        DM->>DM: Fetch from Attic
        DM->>DM: Verify Signature
    end
    
    DM->>Podman: Create Container
    DM->>Podman: Start Container
    Podman-->>DM: Container Running
    
    DM->>HC: Register Health Check
    DM-->>Agent: Deployment Started
    Agent-->>CP: Status: Running
    
    loop Health Check Interval
        HC->>Podman: HTTP Health Check
        Podman-->>HC: Health Status
        HC-->>CP: Report Health
    end
```

## State Machine

```mermaid
stateDiagram-v2
    [*] --> Pending: Deploy Request
    Pending --> Starting: Begin Deployment
    Starting --> Running: Container Started
    Starting --> Failed: Start Error
    Running --> Stopping: Stop Request
    Running --> Failed: Crash/Error
    Stopping --> Stopped: Container Stopped
    Stopped --> [*]
    Failed --> [*]
```

## Requirements

| Requirement | Version |
|-------------|---------|
| Go | 1.24+ |
| Podman | 4.0+ |
| Nix | 2.18+ (with flakes) |
| Attic | Latest (optional) |

## Quick Start

### Development

```bash
# Enter the Nix development shell
nix develop

# Run the agent (connects to local control plane)
make dev

# Or with custom configuration
AGENT_NODE_ID="my-node" \
AGENT_CONTROL_PLANE_ADDR="localhost:8080" \
make dev
```

### Building

```bash
make build        # Build the binary
make test         # Run all tests
make test-property # Run property-based tests
make proto        # Regenerate protobuf code
make lint         # Run linter
```

## Configuration

The agent is configured via environment variables. All variables are prefixed with `AGENT_`.

| Variable | Required | Default | Description |
|----------|:--------:|---------|-------------|
| `AGENT_NODE_ID` | | hostname | Unique node identifier |
| `AGENT_CONTROL_PLANE_ADDR` | ✓ | - | Control plane gRPC address |
| `AGENT_GRPC_PORT` | | `9090` | Agent gRPC server port |
| `AGENT_PODMAN_SOCKET` | | auto-detect | Podman socket path |
| `AGENT_STATE_DIR` | | `/var/lib/narvana-agent` | State persistence directory |
| `AGENT_ATTIC_URL` | | - | Attic binary cache URL |
| `AGENT_ATTIC_TOKEN` | | - | Attic authentication token |
| `AGENT_AUTH_TOKEN` | | - | Control plane auth token |
| `AGENT_HEARTBEAT_INTERVAL` | | `10s` | Heartbeat frequency |
| `AGENT_SHUTDOWN_TIMEOUT` | | `30s` | Graceful shutdown timeout |
| `AGENT_MAX_RESTARTS` | | `3` | Max container restart attempts |
| `AGENT_MAX_CONCURRENT_DEPLOYMENTS` | | `10` | Deployment slot limit |

Configuration can also be loaded from a JSON file by setting `AGENT_CONFIG_FILE`.

## Deployment Types

### OCI Containers

```json
{
  "deployment_id": "my-app-v1",
  "artifact": "docker.io/myorg/myapp:latest",
  "build_type": "oci",
  "config": {
    "resource_tier": "small",
    "ports": [{"container_port": 8080}],
    "env_vars": {"NODE_ENV": "production"}
  }
}
```

### Pure Nix

```json
{
  "deployment_id": "my-nix-app",
  "artifact": "/nix/store/abc123...-myapp",
  "build_type": "pure-nix",
  "config": {
    "resource_tier": "medium",
    "ports": [{"container_port": 3000}]
  }
}
```

### Source-Based (Git/Flake)

```json
{
  "deployment_id": "my-service",
  "source": {
    "source_type": "git",
    "git_repo": "github.com/myorg/myrepo",
    "git_ref": "main",
    "flake_output": "packages.x86_64-linux.default"
  },
  "config": {
    "resource_tier": "small"
  }
}
```

## Resource Tiers

| Tier | Memory | CPU | Use Case |
|------|--------|-----|----------|
| `nano` | 256 MB | 0.25 cores | Sidecars, lightweight services |
| `small` | 512 MB | 0.5 cores | Small APIs, workers |
| `medium` | 1 GB | 1.0 cores | Standard web services |
| `large` | 2 GB | 2.0 cores | Memory-intensive apps |
| `xlarge` | 4 GB | 4.0 cores | Heavy workloads |

## Production Deployment

### systemd Service

```bash
# 1. Build and install
make build
sudo mkdir -p /opt/narvana/node-agent/bin
sudo cp bin/agent /opt/narvana/node-agent/bin/

# 2. Configure
sudo mkdir -p /etc/narvana
sudo cp deploy/node-agent.env.example /etc/narvana/node-agent.env
sudo chmod 600 /etc/narvana/node-agent.env
# Edit /etc/narvana/node-agent.env with production values

# 3. Install service
sudo cp deploy/narvana-agent.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now narvana-agent

# 4. Verify
sudo systemctl status narvana-agent
sudo journalctl -u narvana-agent -f
```

## API Reference

### Agent Service (Inbound)

| RPC | Description |
|-----|-------------|
| `Deploy` | Deploy a new container |
| `Stop` | Stop a running deployment |
| `GetStatus` | Query deployment status |
| `StreamLogs` | Stream container logs |

### Control Plane Client (Outbound)

| RPC | Description |
|-----|-------------|
| `Register` | Register node with control plane |
| `Heartbeat` | Periodic health/capacity updates |
| `WatchCommands` | Receive deployment commands |
| `ReportStatus` | Report deployment state changes |
| `PushLogs` | Stream logs to control plane |

## Project Structure

```
.
├── api/proto/           # Protocol buffer definitions
├── cmd/agent/           # Application entry point
├── deploy/              # Deployment configurations
├── internal/
│   ├── api/             # gRPC server implementation
│   ├── capacity/        # Deployment slot tracking
│   ├── config/          # Configuration loading
│   ├── controlplane/    # Control plane gRPC client
│   ├── deployment/      # Container lifecycle management
│   ├── health/          # HTTP health checking
│   ├── heartbeat/       # Node registration & heartbeats
│   ├── logs/            # Log capture & streaming
│   ├── models/          # Core data types
│   ├── nix/             # Nix/Attic integration
│   ├── podman/          # Podman REST API client
│   ├── resources/       # System resource collection
│   ├── router/          # Caddy routing integration
│   ├── shutdown/        # Graceful shutdown coordination
│   └── state/           # Local state persistence
└── pkg/                 # Public packages
```

## Development

### Prerequisites

```bash
# Enter reproducible dev environment
nix develop
```

This provides: Go toolchain, protoc + plugins, golangci-lint, Attic client

### Testing

```bash
make test           # All tests
make test-property  # Property-based tests only
go test -v ./...    # Verbose output
```

## License

Apache License 2.0 - see [LICENSE](LICENSE) for details.
