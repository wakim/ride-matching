SHELL := bash
GO    ?= go
RACE  ?= -race          # on Windows without gcc: make test RACE=
PKGS  ?= ./...

# --- Local environment (kind + Helm only, see deploy/kind/README.md) ---
KIND_CLUSTER ?= rm
CONTAINER    ?= $(shell command -v docker >/dev/null 2>&1 && echo docker || echo podman)
IMAGE_TAG    ?= dev
# make up OSRM=0 skips the heavy OSRM preparation; NO_OSRM=1 (or RM_NO_OSRM=1)
# is the legacy alias.
OSRM         ?= 1
NO_OSRM      ?=
# make up PANEL=0 skips the panel image/release.
PANEL        ?= 1
# IMAGES=auto (default) rebuilds only when something changed since the last
# build; IMAGES=0 reuses the images in kind, IMAGES=1 forces a rebuild.
IMAGES       ?=
export KIND_CLUSTER CONTAINER IMAGE_TAG OSRM NO_OSRM PANEL IMAGES

.PHONY: lint test test-int build tidy fmt docker cluster up up-ci deploy down cluster-delete
.PHONY: images forwards osrm-smoke e2e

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

# Builds ridematching/<SERVICE>:<IMAGE_TAG>. Usage: make docker SERVICE=ingest
docker:
	@test -n "$(SERVICE)" || (echo "SERVICE is required" && exit 1)
	$(CONTAINER) build --build-arg SERVICE=$(SERVICE) -t ridematching/$(SERVICE):$(IMAGE_TAG) .

# --- Cluster targets: kind + Helm ---
cluster:
	@bash deploy/kind/dev.sh cluster

# Builds and loads the images, installs/updates every release and waits for readiness.
up: cluster
	bash deploy/kind/dev.sh up

# Batch mode is the only mode now: up already waits and exits when everything is ready.
up-ci: up

# Rebuilds the images and rolls out the services on the already running
# cluster. Infra and observability are left alone: use `make up` for those.
# Usage: make deploy [SVC=ingest] [PANEL=0]
deploy:
	bash deploy/kind/dev.sh deploy

# Removes the releases/manifests and deletes the kind cluster.
down:
	-bash deploy/kind/dev.sh down

cluster-delete:
	KIND_EXPERIMENTAL_PROVIDER=$(CONTAINER) kind delete cluster --name $(KIND_CLUSTER)

# Builds the Go service and panel images and loads them into kind.
images:
	bash deploy/kind/dev.sh images

# Port-forwards from deploy/kind/README.md (Ctrl+C to stop).
forwards:
	bash deploy/kind/dev.sh forwards

# Smoke test of OSRM; run it with the 5000 port-forward active (make forwards).
osrm-smoke:
	bash deploy/osrm/smoke.sh

e2e:
	@echo "make e2e: not implemented yet (task Q01)" && exit 1

# --- Load tests (k6, task Q02) ---
PROFILE ?= smoke

.PHONY: load-ingest load-rides
load-ingest:
	k6 run -e PROFILE=$(PROFILE) loadtest/ingest.js

load-rides:
	k6 run -e PROFILE=$(PROFILE) loadtest/rides.js
