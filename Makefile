# Web3 Asset Business Middleware Platform build script (works with GNU Make / Windows Git Bash)
BINARY   := asset-platform
BUILD    := build
GO       := go

.PHONY: build run vet tidy test test-unit test-int clean

# Build the server binary
build:
	$(GO) build -o $(BUILD)/$(BINARY)$(shell go env GOEXE) ./cmd/server

# Run locally (mock chain by default; config.yaml can switch to eth/Sepolia)
run:
	$(GO) run ./cmd/server

tidy:
	$(GO) mod tidy

vet:
	$(GO) vet ./...

# Full test = static checks + pure-logic unit tests + integration tests
test: vet test-unit test-int

# Pure-logic unit tests (no database required)
test-unit:
	$(GO) test ./internal/chain/ ./internal/model/ ./internal/pkg/u/ ./internal/service/ -count=1

# Integration tests (auto-starts embedded PostgreSQL, covering the six major testing key points in the docs; no local PG installation needed)
test-int:
	$(GO) test ./internal/inttest/ -v -count=1 -timeout 9m

clean:
	-@rm -rf $(BUILD)
