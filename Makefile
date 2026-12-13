SHELL := bash
GO    ?= go
RACE  ?= -race          # on Windows without gcc: make test RACE=
PKGS  ?= ./...

# --- Local environment (kind + Helm only, see deploy/kind/README.md) ---
KIND_CLUSTER ?= rm
CONTAINER    ?= $(shell command -v docker >/dev/null 2>&1 && echo docker || echo podman)
IMAGE_TAG    ?= dev
# make up OSRM=0 skips the OSRM image and deployment; NO_OSRM=1 (or
# RM_NO_OSRM=1) is the legacy alias.
OSRM         ?= 1
NO_OSRM      ?=
# make up OSRM_DATA=1 rebuilds the cached OSRM graph image (the first build
# runs the OSRM preparation; later builds reuse the image layers).
OSRM_DATA    ?=
# make up PANEL=0 skips the panel image/release.
PANEL        ?= 1
# IMAGES=auto (default) rebuilds only when something changed since the last
# build; IMAGES=0 reuses the images in kind, IMAGES=1 forces a rebuild.
IMAGES       ?=
export KIND_CLUSTER CONTAINER IMAGE_TAG OSRM NO_OSRM OSRM_DATA PANEL IMAGES

.PHONY: lint test test-int build tidy fmt docker cluster up up-ci deploy down cluster-delete
.PHONY: images osrm-image forwards hosts osrm-smoke e2e chaos-valkey chaos-worker chaos-relay
.PHONY: dlq-image dlq-list dlq-replay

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

# Builds (and loads, when the cluster is up) the OSRM graph image. The first
# build runs the ~16 min preparation (deploy/osrm/README.md).
osrm-image:
	bash deploy/kind/dev.sh osrm-image

# Port-forwards from deploy/kind/README.md (Ctrl+C to stop).
forwards:
	bash deploy/kind/dev.sh forwards

# Prints the hosts entries for the local ingress (*.rm.local, deploy/kind/README.md).
hosts:
	bash deploy/kind/dev.sh hosts

# Smoke test of OSRM; run it with the 5000 port-forward active (make forwards).
osrm-smoke:
	bash deploy/osrm/smoke.sh

# E2E suite against the running cluster (task Q01). The suite's TIME_WARP
# must match the cluster: E2E_TIME_WARP=10 make e2e
e2e:
	$(GO) test -tags e2e -count=1 -timeout 45m -p 1 ./tests/e2e/...

# --- Chaos targets used by the E2E suite (Q01, CHANGES.md C26) ---
# Restarts Valkey and waits for the rollout.
chaos-valkey:
	kubectl -n rm-infra rollout restart deployment/valkey
	kubectl -n rm-infra rollout status deployment/valkey --timeout=5m

# Kills the first worker pod (KEDA recreates it).
chaos-worker:
	@pod=$$(kubectl -n rm get pods -l app.kubernetes.io/name=worker -o jsonpath='{.items[0].metadata.name}'); \
	test -n "$$pod" || { echo "chaos-worker: no worker pod found"; exit 1; }; \
	echo "chaos-worker: deleting $$pod"; \
	kubectl -n rm delete pod "$$pod" --wait=false

# Finds the relay leader (rm_relay_is_leader == 1 on its admin port) and
# deletes it; the other replica takes the advisory lock.
chaos-relay:
	@set -euo pipefail; \
	leader=""; i=0; \
	for pod in $$(kubectl -n rm get pods -l app.kubernetes.io/name=relay -o jsonpath='{.items[*].metadata.name}'); do \
	  i=$$((i+1)); port=$$((19090+i)); \
	  kubectl -n rm port-forward "pod/$$pod" "$$port:9090" >/dev/null 2>&1 & pf=$$!; \
	  for try in 1 2 3 4 5; do \
	    if curl -sf "http://127.0.0.1:$$port/metrics" | grep -Eq '^rm_relay_is_leader({.*})? 1$$'; then leader=$$pod; break; fi; \
	    if [ -n "$$leader" ]; then break; fi; \
	    sleep 1; \
	  done; \
	  kill $$pf >/dev/null 2>&1 || true; wait $$pf 2>/dev/null || true; \
	  if [ -n "$$leader" ]; then break; fi; \
	done; \
	test -n "$$leader" || { echo "chaos-relay: no relay leader found"; exit 1; }; \
	echo "chaos-relay: deleting leader $$leader"; \
	kubectl -n rm delete pod "$$leader" --wait=false

# --- DLQ tool (E02) ---
# Kafka is not reachable from the host (the broker advertises its internal
# address), so the tool runs as a one-off pod in the cluster. LIMIT caps the
# records read from ride-events.dlq; DRY_RUN=1 only prints what dlq-replay
# would send.
DLQ_IMAGE ?= ridematching/dlq:$(IMAGE_TAG)
LIMIT     ?= 20

dlq-image:
	$(CONTAINER) build --build-arg SERVICE=dlq -t $(DLQ_IMAGE) .
	@if [ "$(CONTAINER)" = podman ]; then \
	  dir=$$(mktemp -d); tar="$$dir/image.tar"; \
	  $(CONTAINER) tag $(DLQ_IMAGE) docker.io/$(DLQ_IMAGE); \
	  $(CONTAINER) save -o "$$tar" docker.io/$(DLQ_IMAGE); \
	  KIND_EXPERIMENTAL_PROVIDER=podman kind load image-archive "$$tar" --name $(KIND_CLUSTER); \
	  rm -rf "$$dir"; \
	else \
	  kind load docker-image $(DLQ_IMAGE) --name $(KIND_CLUSTER); \
	fi

dlq-list: dlq-image
	kubectl -n rm run --rm -i --restart=Never --image=$(DLQ_IMAGE) dlq-list-$$$$ -- --list --limit $(LIMIT)

dlq-replay: dlq-image
	kubectl -n rm run --rm -i --restart=Never --image=$(DLQ_IMAGE) dlq-replay-$$$$ -- --replay --limit $(LIMIT) $(if $(DRY_RUN),--dry-run,)

# --- Load tests (k6, task Q02) ---
PROFILE ?= smoke

.PHONY: load-ingest load-rides
load-ingest:
	k6 run -e PROFILE=$(PROFILE) loadtest/ingest.js

load-rides:
	k6 run -e PROFILE=$(PROFILE) loadtest/rides.js
