# fpvt2gfpv — run `make help` for the targets.

VERSION ?= $(shell sed -n 's/^var version = "\(.*\)".*/\1/p' main.go)
LDFLAGS := -s -w -X main.version=$(VERSION)
SPEED   ?= 1
PILOTS  ?= 12

ifeq ($(OS),Windows_NT)
BINARY := fpvt2gfpv.exe
else
BINARY := fpvt2gfpv
endif

.DEFAULT_GOAL := build
.PHONY: help build run sim test race vet fmt check release clean

help: ## List the targets
	@grep -E '^[a-z]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "  make %-8s %s\n", $$1, $$2}'

build: ## Build fpvt2gfpv for this computer
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) .

run: ## Start the control page on http://localhost:8099 (settings in ./dev-data)
	go run . -data ./dev-data

sim: ## Simulate FPVTrackside on localhost:8080 (SPEED=5 runs 5x faster; PILOTS=, SEED=, LOOP=1)
	go run ./cmd/fpvt-sim -speed $(SPEED) -pilots $(PILOTS) $(if $(SEED),-seed $(SEED),) $(if $(LOOP),-loop,)

test: ## Run the tests
	go test ./...

race: ## Run the tests with the race detector
	go test -race ./...

vet: ## Run go vet
	go vet ./...

fmt: ## Format the Go code
	gofmt -w .

check: ## Fail on unformatted code, then vet and test
	@test -z "$$(gofmt -l .)" || { echo "not formatted:"; gofmt -l .; exit 1; }
	go vet ./...
	go test ./...

release: ## Build Windows, Linux and macOS binaries into dist/ (VERSION=x.y.z to override)
	scripts/release.sh $(VERSION)

clean: ## Remove the built binaries
	rm -f fpvt2gfpv fpvt2gfpv.exe
	rm -rf dist
