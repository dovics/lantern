.PHONY: help web-install web-build build run dev test vet docker-build docker-up docker-down clean

BINARY := bin/lantern
IMAGE  := lantern:latest
VERSION := $(shell tr -d '[:space:]' < VERSION)

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

web-install: ## Install frontend dependencies
	cd web && npm ci --no-audit --no-fund

web-build: ## Build the frontend into web/dist and sync into internal/web/dist
	cd web && npm run build

build: web-build ## Build the static Go binary with embedded frontend
	CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -ldflags="-s -w -X 'main.version=$(VERSION)'" -o $(BINARY) ./cmd/lantern

run: build ## Build and run locally on :18080 (DB at ./data/lantern.db)
	LANTERN_SEED_DEMO=$${LANTERN_SEED_DEMO:-1} $(BINARY)

dev: ## Run backend with `go run` (frontend served from web/dist embed)
	GOTOOLCHAIN=local go run ./cmd/lantern

vet: ## Run go vet
	GOTOOLCHAIN=local go vet ./...

test: ## Run Go tests (unit; no privileges or real network needed)
	GOTOOLCHAIN=local go test ./...

test-integration: ## Run scanner integration tests (needs root/CAP_NET_RAW + host network)
	GOTOOLCHAIN=local CGO_ENABLED=0 go test -tags integration -v ./internal/scanner/

docker-build: ## Build the Docker image
	docker build -t $(IMAGE) .

docker-up: ## Build and start via docker compose (host network)
	docker compose up -d --build

docker-down: ## Stop the compose stack
	docker compose down

clean: ## Remove build artifacts (keeps node_modules)
	rm -rf bin web/dist internal/web/dist/assets internal/web/dist/index.html internal/web/dist/favicon.svg data
