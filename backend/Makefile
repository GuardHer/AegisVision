.PHONY: proto sqlc lint test test-integration build-all tidy

BIN_DIR := bin
SERVICES := aegis-api aegis-scheduler aegis-ingest aegis-ws aegis-dispatcher aegis-agent aegis-updater
VERSION ?= $(shell tr -d ' \r\n' < ../VERSION 2>/dev/null || echo 0.1.0)
GIT_COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)
LDFLAGS := -s -w \
	-X aegisvision/backend/internal/version.Version=$(VERSION) \
	-X aegisvision/backend/internal/version.GitCommit=$(GIT_COMMIT) \
	-X aegisvision/backend/internal/version.BuildTime=$(BUILD_TIME)

proto:
	cd api/proto && buf lint && buf generate
	python -m grpc_tools.protoc -I api/proto/runtime/v1 --python_out=../runtime/unified-runtime/aegis_runtime/pb --grpc_python_out=../runtime/unified-runtime/aegis_runtime/pb api/proto/runtime/v1/runtime.proto

sqlc:
	sqlc generate -f sqlc.yaml

lint:
	golangci-lint run ./...

test:
	go test -race ./...

test-integration:
	go test -race -tags=integration ./...

build-all:
	@mkdir -p $(BIN_DIR)
	@for svc in $(SERVICES); do \
		echo "Building $$svc (v$(VERSION) $(GIT_COMMIT))..."; \
		CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/$$svc ./cmd/$$svc; \
	done

tidy:
	go mod tidy
