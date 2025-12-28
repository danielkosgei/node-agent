.PHONY: proto build test clean dev dev-stop lint help

# Proto generation
proto:
	protoc --go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative \
		api/proto/agent.proto
	protoc --go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative \
		api/proto/controlplane.proto

# Build
build:
	go build -o bin/agent ./cmd/agent

# Test
test:
	go test -v ./...

test-property:
	go test -v -run Property ./...

# Clean
clean:
	rm -rf bin/

# Lint
lint:
	golangci-lint run ./...

# Development (run inside nix develop)
dev:
	@echo "Starting Node Agent..."
	AGENT_NODE_ID="$${AGENT_NODE_ID:-dev-node-1}" \
	AGENT_CONTROL_PLANE_ADDR="$${AGENT_CONTROL_PLANE_ADDR:-localhost:8080}" \
	AGENT_PODMAN_SOCKET="$${AGENT_PODMAN_SOCKET:-/run/user/$$(id -u)/podman/podman.sock}" \
	AGENT_GRPC_PORT="$${AGENT_GRPC_PORT:-50051}" \
	AGENT_STATE_DIR="$${AGENT_STATE_DIR:-./.agent-state}" \
	AGENT_ATTIC_URL="$${AGENT_ATTIC_URL:-http://localhost:5000/narvana}" \
	go run ./cmd/agent

dev-stop:
	@pkill -f "go run ./cmd/agent" 2>/dev/null || true
	@pkill -f "bin/agent" 2>/dev/null || true
	@echo "Agent stopped"

# Help
help:
	@echo "Narvana Node Agent"
	@echo ""
	@echo "Prerequisites: Run 'nix develop' first to enter dev shell"
	@echo ""
	@echo "Development:"
	@echo "  make dev         - Run agent (foreground)"
	@echo "  make dev-stop    - Stop agent"
	@echo ""
	@echo "Environment variables (with defaults):"
	@echo "  AGENT_NODE_ID            - Node identifier (dev-node-1)"
	@echo "  AGENT_CONTROL_PLANE_ADDR - Control plane address (localhost:8080)"
	@echo "  AGENT_GRPC_PORT          - Agent gRPC port (50051)"
	@echo ""
	@echo "Build & Test:"
	@echo "  make build       - Build binary"
	@echo "  make test        - Run all tests"
	@echo "  make proto       - Generate protobuf code"
