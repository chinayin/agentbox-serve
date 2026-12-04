.DEFAULT_GOAL := help
.PHONY: help build run clean test lint lint-fix fmt check release install-tools ensure-lint ensure-goreleaser

APP     := agentbox-serve
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

# Pinned tools live in ./bin; versions come from the dotfiles, never from a global install
GOLANGCI_VERSION   := $(shell cat .golangci-lint-version)
GOLANGCI           := ./bin/golangci-lint
GORELEASER_VERSION := $(shell cat .goreleaser-version)
GORELEASER         := ./bin/goreleaser
KEEP_TOOLS         := golangci-lint goreleaser

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  make %-13s - %s\n", $$1, $$2}'

build: clean ## Compile
	@go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(APP) ./cmd/$(APP)

run: build ## Run
	@./bin/$(APP) --help

clean: ## Clean build output (keeps the pinned tools in bin/)
	@[ ! -d bin ] || find bin -mindepth 1 -maxdepth 1 $(foreach t,$(KEEP_TOOLS),! -name "$(t)") -exec rm -rf {} +
	@rm -rf dist/

ensure-lint:
	@if [ ! -x "$(GOLANGCI)" ] || ! "$(GOLANGCI)" version 2>/dev/null | grep -q "$(GOLANGCI_VERSION:v%=%)"; then \
		curl -sSfL https://golangci-lint.run/install.sh | sh -s -- -b ./bin "$(GOLANGCI_VERSION)"; \
	fi

ensure-goreleaser:
	@if [ ! -x "$(GORELEASER)" ] || ! "$(GORELEASER)" --version 2>/dev/null | grep -q "$(GORELEASER_VERSION:v%=%)"; then \
		mkdir -p bin && \
		curl -sSfL "https://github.com/goreleaser/goreleaser/releases/download/$(GORELEASER_VERSION)/goreleaser_$$(uname -s)_$$(uname -m | sed 's/aarch64/arm64/').tar.gz" \
			| tar -xz -C bin goreleaser; \
	fi

install-tools: ensure-lint ensure-goreleaser ## Install the pinned tools to ./bin
	@echo "golangci-lint $(GOLANGCI_VERSION), goreleaser $(GORELEASER_VERSION) ready in ./bin"

test: ## Run tests
	@go test -v -race -count=1 -timeout 120s ./...

lint: ensure-lint ## Run linter (pinned version)
	@$(GOLANGCI) run ./...

lint-fix: ensure-lint ## Run linter with auto-fix
	@$(GOLANGCI) run --fix ./...

fmt: lint-fix ## Format code (lint + fix)
	@echo "Code formatted!"

check: fmt lint test ## Full local check (run before commit)
	@echo "All checks passed!"

release: ensure-goreleaser ## Package release archives locally (snapshot, nothing published)
	@$(GORELEASER) release --snapshot --clean --skip=publish
