BINARY  := brine
BIN_DIR := bin
CMD     := ./cmd/brine
PKL     ?= pkl

# Brine and Dill share one version.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -ldflags "-X main.version=$(VERSION) -s -w"
# Dill links the engine libraries, which need these build tags.
BUILD_TAGS := containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs
export GOFLAGS := -tags=$(BUILD_TAGS)
BUF_VERSION := v1.76.0
HELPER := dill/internal/envhelper

.PHONY: all build brinectl dill helper dist clean run web test test-race vet proto schema validate integration-test integration-test-offline realstack-test docker help

all: build

## build: build brine, brinectl and Dill's programs into bin/
build: web dill brinectl
	go build -tags "$(BUILD_TAGS),embedhelper" $(LDFLAGS) -o $(BIN_DIR)/$(BINARY) $(CMD)
	@echo "built $(BIN_DIR)/$(BINARY) ($(VERSION))"

## brinectl: build only Brine's command-line tool into bin/
brinectl:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath $(LDFLAGS) -o $(BIN_DIR)/brinectl ./cmd/brinectl

## dill: build only Dill's programs (dill, dill-import) into bin/
dill: helper
	@mkdir -p $(BIN_DIR)
	go build -tags "$(BUILD_TAGS),embedhelper" $(LDFLAGS) -o $(BIN_DIR)/ ./dill/cmd/...

## helper: build the program that sets secret variables, for the embedhelper tag
# Nothing of this build or its version goes in, so that the same source and Go
# make the same file: containers mount it by its content.
helper:
	@set -e; for arch in amd64 arm64; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch GOFLAGS= go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o $(HELPER)/helper-linux-$$arch ./$(HELPER)/helper; \
	done

## dist: build the released programs into bin/dist/: dill and brine, each with Pkl inside, and brinectl
dist: web helper
	python3 dill/scripts/embed-pkl.py
	@set -e; for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do \
		os=$${target%/*} arch=$${target#*/}; \
		for program in dill/cmd/dill cmd/brine cmd/brinectl; do \
			out=$(BIN_DIR)/dist/$${program##*/}-$$os-$$arch; \
			echo "$$out"; \
			CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -tags "$(BUILD_TAGS),embedpkl,embedhelper" $(LDFLAGS) -o $$out ./$$program; \
		done; \
	done

## web: install frontend dependencies and build embedded web assets
web:
	@# Through a link, npm ci would empty the folder of another checkout.
	[ -L node_modules ] || npm ci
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

## schema: rewrite the stack editor's schema data from dill/dill.pkl
schema:
	PKL=$(PKL) go test ./internal/editorschema -run Matches -count=1 -update

# The example that names the schema as a user does, which only Dill can read.
SHORT_EXAMPLE := dill/examples/remote/compose.pkl

## validate: check and package Dill's schema and examples (PKL=<the pinned pkl>)
validate:
	cd dill && PKL=$(PKL) python3 scripts/package-schema.py --version 0.0.0 --output /tmp/dill-out
	@set -e; for f in $(filter-out $(SHORT_EXAMPLE),$(wildcard dill/examples/*/compose.pkl)) dill/examples/overrides/my-server.pkl $(wildcard dill/examples/templates/*/compose.pkl); do \
		echo "eval $$f"; \
		$(PKL) eval "$$f" > /dev/null; \
	done
	DILL_PKL_PATH="$$(command -v $(PKL))" go run ./dill/cmd/dill -f $(SHORT_EXAMPLE) validate
	cd dill && PKL=$(PKL) python3 -m unittest discover -s scripts -p 'test_*.py'
	PKL=$(PKL) go test ./internal/editorschema -count=1

# The engine tests share one fresh dill unless the caller supplied a binary.
# They take close to Go's default 10m test timeout, so set one explicitly
# (override with DILL_TEST_SUITE_TIMEOUT).
ifeq ($(DILL_BINARY),)
integration-test integration-test-offline realstack-test: dill
endif
# The tests that use the host package start containers themselves.
integration-test integration-test-offline realstack-test: helper
INTEGRATION_TEST = DILL_BINARY="$${DILL_BINARY:-$(CURDIR)/$(BIN_DIR)/dill}" go test -tags "$(BUILD_TAGS),embedhelper,integration" ./dill/test/integration -count=1 -timeout $${DILL_TEST_SUITE_TIMEOUT:-75m} -v $(if $(DILL_TEST_RUN),-run '$(DILL_TEST_RUN)')

## integration-test: run Dill's engine tests on a throwaway engine (DILL_TEST_ENGINE=docker or podman)
integration-test:
	@case "$${DILL_TEST_ENGINE:-$${DILL_ENGINE:-}}" in docker|podman) ;; *) echo 'Set DILL_TEST_ENGINE=docker or podman for engine integration tests' >&2; exit 1;; esac
	$(INTEGRATION_TEST)

## integration-test-offline: run the engine tests that need no engine
# It must not inherit opt-ins for destructive engine fixtures.
integration-test-offline:
	DILL_TEST_ENGINE= DILL_ENGINE= $(INTEGRATION_TEST)

## realstack-test: run whole stacks on a throwaway engine (DILL_REALSTACK=full runs all of them)
# They have their own CI jobs, to keep them out of the time limit of the engine tests.
realstack-test:
	@case "$${DILL_TEST_ENGINE:-$${DILL_ENGINE:-}}" in docker|podman) ;; *) echo 'Set DILL_TEST_ENGINE=docker or podman for real stack tests' >&2; exit 1;; esac
	DILL_REALSTACK="$${DILL_REALSTACK:-short}" $(INTEGRATION_TEST) -run '^TestRealStacks$$'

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
