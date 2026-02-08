.PHONY: help build up down logs restart test clean

help: ## Show this help message
	@echo 'Usage: make [target]'
	@echo ''
	@echo 'Available targets:'
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z_-]+:.*?## / {printf "  %-15s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build Docker images
	docker compose build

up: ## Start all services (ClickHouse + scanner + API)
	@if [ ! -f .env ]; then echo "Error: .env file not found. Run 'cp .env.example .env' and set RPC_URL first." && exit 1; fi
	@grep -q '^RPC_URL=.\+' .env 2>/dev/null || { echo "Error: RPC_URL is not set in .env"; exit 1; }
	docker compose up -d

down: ## Stop all services
	docker compose down

logs: ## Tail service logs
	docker compose logs -f

restart: ## Restart all services
	docker compose restart

test: ## Run API smoke tests
	@bash test-api.sh

test-docker: ## Full Docker integration test
	@bash test-with-docker.sh

status: ## Show running containers
	docker compose ps

clean: ## Stop services and remove volumes
	docker compose down -v

.DEFAULT_GOAL := help
