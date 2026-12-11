SHELL := bash
GO    ?= go
RACE  ?= -race          # on Windows without gcc: make test RACE=
PKGS  ?= ./...

.PHONY: lint test test-int build tidy fmt docker cluster up up-ci down cluster-delete e2e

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

# --- Cluster targets: I01 (up/down/cluster) and Q01 (e2e) ---
KIND_CLUSTER ?= rm

cluster:
	@kind get clusters | grep -qx '$(KIND_CLUSTER)' || kind create cluster --config deploy/kind/kind-config.yaml
	@kubectl config use-context kind-$(KIND_CLUSTER)

up: cluster
	tilt up

# Starts everything in batch mode and exits 0 when all resources are ready.
up-ci: cluster
	tilt ci --timeout 45m

down:
	-tilt down
	kind delete cluster --name $(KIND_CLUSTER)

cluster-delete:
	kind delete cluster --name $(KIND_CLUSTER)

e2e:
	@echo "make e2e: not implemented yet (task Q01)" && exit 1