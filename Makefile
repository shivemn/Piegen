# On Windows, run these from Git Bash or WSL, or copy the commands into PowerShell.
GO_PKGS := ./gateway/... ./railsim/... ./learn/warmup/...
COMPOSE := docker compose -f deploy/docker-compose.yml

.PHONY: help fmt fmt-check vet test cover db-test itest up down logs gateway railsim warmup ci

help: ## List targets
	@grep -E '^[a-z-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-10s %s\n", $$1, $$2}'

fmt: ## Format all Go code
	gofmt -w gateway railsim learn

fmt-check: ## Fail if any Go file is not formatted
	@out=$$(gofmt -l gateway railsim learn); if [ -n "$$out" ]; then echo "$$out"; exit 1; fi

vet: ## Static checks
	go vet $(GO_PKGS)

test: ## All tests with the race detector
	go test -race -count=1 $(GO_PKGS)

cover: ## Coverage report for the gateway
	go test -coverprofile=coverage.out ./gateway/... && go tool cover -func=coverage.out | tail -1

db-test: ## Migrations up/down + SQL tests (needs an empty DB in DATABASE_URL)
	bash gateway/db/run_sql_tests.sh

itest: ## Go integration tests (needs an empty DB in PIEGEN_TEST_DATABASE_URL)
	go test -tags integration -count=1 -p 1 ./gateway/internal/...

up: ## Start Postgres, Valkey, NATS, the simulator and the gateway
	$(COMPOSE) up -d --build

down: ## Stop the local stack
	$(COMPOSE) down

logs: ## Follow logs from the local stack
	$(COMPOSE) logs -f

gateway: ## Run the gateway from source on :8080
	go run ./gateway/cmd/gateway

railsim: ## Run the UPI simulator from source on :8090
	go run ./railsim/cmd/railsim

warmup: ## Run the Go warm-up service on :8081
	go run ./learn/warmup/cmd/warmup

ci: fmt-check vet test ## What CI runs
