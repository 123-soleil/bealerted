BINARY  := bealerted
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show this help
	@awk -F ':.*## ' '/^[a-z-]+:.*## / {printf "  %-12s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: build
build: ## Build a static binary into bin/
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/$(BINARY) ./cmd/$(BINARY)

.PHONY: test
test: ## Run the tests with the race detector
	go test -race -shuffle=on ./...

.PHONY: cover
cover: ## Measure test coverage
	go test -coverpkg=./... -coverprofile=coverage.out ./test/...
	go tool cover -func=coverage.out

.PHONY: vet
vet: ## Run go vet
	go vet ./...

.PHONY: fmt
fmt: ## Format the code
	gofmt -w cmd internal test

.PHONY: fmt-check
fmt-check: ## Check formatting without changing files
	@files="$$(gofmt -l cmd internal test)" || exit 1; \
	if [ -n "$$files" ]; then echo "Not formatted (run make fmt):"; echo "$$files"; exit 1; fi

.PHONY: tidy-check
tidy-check: ## Check that go.mod and go.sum are tidy
	go mod tidy -diff

.PHONY: check
check: fmt-check tidy-check vet test build ## Run all checks
