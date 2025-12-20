.PHONY: proto build test clean

proto:
	protoc --go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative \
		api/proto/agent.proto

build:
	go build -o bin/agent ./cmd/agent

test:
	go test -v ./...

clean:
	rm -rf bin/
