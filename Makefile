BINARY  := brine
BIN_DIR := bin
CMD     := ./cmd/brine

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -ldflags "-X main.version=$(VERSION) -s -w"
# Dill's host package links the engine libraries, which need these build tags.
BUILD_TAGS := containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs
export GOFLAGS := -tags=$(BUILD_TAGS)
BUF_VERSION := v1.76.0

.PHONY: all build clean run web test test-race vet proto dill-goldens docker help

all: build

## build: compile and place binary in bin/
build: web
	@mkdir -p $(BIN_DIR)
	go build $(LDFLAGS) -o $(BIN_DIR)/$(BINARY) $(CMD)
	@echo "built $(BIN_DIR)/$(BINARY) ($(VERSION))"

## web: install frontend dependencies and build embedded web assets
web:
	npm ci
	npm run build:web

## run: build and run with defaults
run: build
	./$(BIN_DIR)/$(BINARY) --dev

## test: run unit tests
test:
	go test ./...

## test-race: run unit tests with the race detector
test-race:
	go test -race ./...

## vet: run go vet
vet:
	go vet ./...

## proto: regenerate the agent API from internal/agentapi/agent.proto
proto:
	go run github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION) lint
	go run github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION) generate

## dill-goldens: vendor Dill's golden fixtures for the pinned release (DILL=<dill checkout>)
dill-goldens:
	./scripts/refresh-dill-goldens.sh "$(DILL)"

## docker: build the container image
IMAGE ?= brine
TAG ?= $(VERSION)
docker:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(TAG) .

## clean: remove the bin/ directory
clean:
	@rm -rf $(BIN_DIR)
	@echo "cleaned"

## help: list available targets
help:
	@grep -E '^## ' Makefile | sed 's/^## /  /'
