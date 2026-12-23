BINARY_NAME=neo-cdn
CMD=.
CONFIG=configs/config.yaml

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS = -s -w \
	-X github.com/pcmehrdad/neo-cdn/internal/version.Version=$(VERSION) \
	-X github.com/pcmehrdad/neo-cdn/internal/version.Commit=$(COMMIT) \
	-X github.com/pcmehrdad/neo-cdn/internal/version.BuildDate=$(BUILD_DATE)

.PHONY: all run build test test-race fmt fmt-check vet tidy clean kill bootstrap docker-build build-push compose-up compose-down help

all: run

## run: run the server with the default config
run:
	go run $(CMD) --config $(CONFIG)

## build: compile a static binary with version metadata (VERSION= COMMIT= override)
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY_NAME) $(CMD)

## test: run all tests
test:
	go test ./...

## test-race: run all tests with the race detector (same as CI)
test-race:
	go test -race -count=1 ./...

## fmt: format all Go code
fmt:
	go fmt ./...

## fmt-check: fail if any file needs gofmt (same as CI)
fmt-check:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)

## vet: run go vet
vet:
	go vet ./...

## tidy: sync go.mod/go.sum
tidy:
	go mod tidy

## clean: remove build artifacts
clean:
	go clean
	rm -f $(BINARY_NAME)
	rm -rf dist

## kill: free default ports (4101-4103)
kill:
	@for p in 4101 4102 4103; do lsof -ti:$$p | xargs -r kill -9 2>/dev/null || true; done
	@echo "freed ports 4101-4103 (if any)"

## bootstrap: NTP + clusterability checks
bootstrap:
	@chmod +x scripts/bootstrap.sh
	./scripts/bootstrap.sh $(CONFIG)

## docker-build: build the Docker image locally
docker-build:
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		-t ghcr.io/pcmehrdad/neo-cdn:latest .

## build-push: multi-arch buildx push to registry
build-push:
	./build-push.sh

## compose-up: build and start the stack
compose-up:
	docker compose up -d --build

## compose-down: stop the stack
compose-down:
	docker compose down

## help: list targets
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## //'
