SHELL := bash
GO    ?= go
RACE  ?= -race          # on Windows without gcc: make test RACE=
PKGS  ?= ./...

.PHONY: lint test test-int build tidy fmt docker up down e2e

lint:
	golangci-lint run $(PKGS)

test:
	$(GO) test $(RACE) -count=1 $(PKGS)

test-int:
	$(GO) test $(RACE) -count=1 -tags=integration -timeout=15m $(PKGS)

build:
	$(GO) build $(PKGS)

tidy:
	$(GO) mod tidy

fmt:
	golangci-lint fmt

# Builds ridematching/<SERVICE>:dev. Usage: make docker SERVICE=ingest
docker:
	@test -n "$(SERVICE)" || (echo "SERVICE is required" && exit 1)
	docker build --build-arg SERVICE=$(SERVICE) -t ridematching/$(SERVICE):dev .

# --- Cluster targets: implemented by I01 (up/down) and Q01 (e2e) ---
up:
	@echo "make up: not implemented yet (task I01)" && exit 1

down:
	@echo "make down: not implemented yet (task I01)" && exit 1

e2e:
	@echo "make e2e: not implemented yet (task Q01)" && exit 1