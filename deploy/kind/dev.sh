#!/usr/bin/env bash
# Helm-only local environment on kind (replaces the old Tilt workflow).
#
# Usage: deploy/kind/dev.sh <cluster|up|deploy|down|images|repos|forwards|hosts>
# Normally called through make (see Makefile): make cluster / up / down / ...
#
# Environment (set by the Makefile; all optional):
#   KIND_CLUSTER  kind cluster name (default: rm)
#   CONTAINER     container CLI used for image builds (default: docker if present, else podman)
#   IMAGE_TAG     image tag (default: dev)
#   OSRM          1 to deploy OSRM, 0 to skip it (default: 1)
#   NO_OSRM       legacy alias: 1 means skip OSRM (RM_NO_OSRM is accepted too)
#   OSRM_DATA     auto (default) builds the OSRM graph image only when it is
#                 missing; 1 forces a rebuild (the first build is ~16 min)
#   PANEL         1 to build/deploy the panel, 0 to skip it (default: 1)
#   IMAGES        auto (default) builds only when the sources changed since the
#                 last build; 0 reuses the images already in kind; 1 forces a
#                 rebuild
#   SVC           only touch this service in images/services/deploy (default: all)
#
# Dependency order (the old deps() semantics from deploy/kind/lib/Tiltfile):
#   namespaces
#     -> rm-secrets
#     -> local-path-provisioner (default StorageClass)
#     -> redpanda -> redpanda-topics
#     -> postgres -> migrate
#     -> valkey
#     -> temporal (I05, not implemented yet: skipped with a warning)
#     -> metrics-server, keda -> scaling
#     -> kps -> tempo -> otel-collector -> loki -> pyroscope -> alloy, obs-extras
#     -> osrm (graph image -> Deployment)
#     -> services: ingest, gateway, relay, rideapi, worker, processor, simulator, panel
#        (each one waits only for the dependencies that are actually deployed)

set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cd "$ROOT"

KIND_CLUSTER=${KIND_CLUSTER:-rm}
CONTEXT=kind-$KIND_CLUSTER
CONTAINER=${CONTAINER:-$(command -v docker >/dev/null 2>&1 && echo docker || echo podman)}
IMAGE_TAG=${IMAGE_TAG:-dev}
OSRM=${OSRM:-1}
if [ "${NO_OSRM:-}" = 1 ] || [ "${RM_NO_OSRM:-}" = 1 ]; then
  OSRM=0
fi
OSRM_DATA=${OSRM_DATA:-auto}
PANEL=${PANEL:-1}
IMAGES=${IMAGES:-auto}
SVC=${SVC:-}
HELM_TIMEOUT=${HELM_TIMEOUT:-10m}
SERVICE_WAIT_TIMEOUT=${SERVICE_WAIT_TIMEOUT:-5m}

if [ -z "${KIND_EXPERIMENTAL_PROVIDER:-}" ]; then
  export KIND_EXPERIMENTAL_PROVIDER=$CONTAINER
fi

log()  { printf '\n==> %s\n' "$*"; }
warn() { printf 'WARN: %s\n' "$*" >&2; }
need() { command -v "$1" >/dev/null 2>&1 || { echo "missing required command: $1" >&2; exit 1; }; }
# SVC filter: with SVC set, only that service is built, upgraded or rolled out.
selected() { [ -z "$SVC" ] || [ "$SVC" = "$1" ]; }

cluster() {
  need kind
  need kubectl
  if ! kind get clusters 2>/dev/null | grep -qx "$KIND_CLUSTER"; then
    log "creating kind cluster $KIND_CLUSTER (Kubernetes 1.37.0)"
    kind create cluster --name "$KIND_CLUSTER" --config deploy/kind/kind-config.yaml
  fi
  kubectl config use-context "$CONTEXT" >/dev/null
  log "using context $CONTEXT"
}

repos() {
  need helm
  log "helm repositories"
  helm repo add --force-update redpanda https://charts.redpanda.com
  helm repo add --force-update prometheus-community https://prometheus-community.github.io/helm-charts
  helm repo add --force-update grafana-community https://grafana-community.github.io/helm-charts
  helm repo add --force-update grafana https://grafana.github.io/helm-charts
  helm repo add --force-update open-telemetry https://open-telemetry.github.io/opentelemetry-helm-charts
  helm repo add --force-update temporal https://go.temporal.io/helm-charts
  helm repo add --force-update traefik https://traefik.github.io/charts
  helm repo add --force-update cnpg https://cloudnative-pg.github.io/charts
  helm repo add --force-update kedacore https://kedacore.github.io/charts
  helm repo add --force-update metrics-server https://kubernetes-sigs.github.io/metrics-server/
  helm repo update
}

# kind compares image names literally. Podman stores local builds as
# localhost/<image>, while Kubernetes resolves <image> to docker.io/<image>, so
# for podman we save the fully qualified name and import the archive.
load_image() { # image
  local image=$1
  if [ "$CONTAINER" = podman ]; then
    local dir tar
    dir=$(mktemp -d)
    tar="$dir/image.tar"
    "$CONTAINER" tag "$image" "docker.io/$image"
    "$CONTAINER" save -o "$tar" "docker.io/$image"
    kind load image-archive "$tar" --name "$KIND_CLUSTER"
    rm -rf "$dir"
  else
    kind load docker-image "$image" --name "$KIND_CLUSTER"
  fi
}

# Fingerprint of what a build would produce: git state (commit, tracked diff,
# untracked files), the kind node, image tag, panel and SVC filter. It is
# written to .git/rm-dev-images.stamp after a successful build and `images`
# skips the build while it still matches.
images_fingerprint() {
  git rev-parse --git-dir >/dev/null 2>&1 || return 0
  local node
  node=$("$CONTAINER" inspect --format '{{.Id}}' "${KIND_CLUSTER}-control-plane" 2>/dev/null || echo unknown)
  {
    git rev-parse HEAD
    git diff HEAD
    git ls-files --others --exclude-standard
    printf 'node=%s tag=%s panel=%s svc=%s\n' "$node" "$IMAGE_TAG" "$PANEL" "$SVC"
  } | git hash-object --stdin
}

images_stamp() { printf '%s/rm-dev-images.stamp' "$(git rev-parse --git-dir)"; }

images() {
  need kind
  need "$CONTAINER"
  local svc fp stamp
  fp=$(images_fingerprint)
  stamp=$(images_stamp)
  if [ "$IMAGES" = 0 ]; then
    log "images: skipped (IMAGES=0)"
    return
  fi
  if [ "$IMAGES" = auto ] && [ -n "$fp" ] && [ -f "$stamp" ] && [ "$(cat "$stamp")" = "$fp" ]; then
    log "images: nothing changed since the last build (IMAGES=1 forces a rebuild)"
    return
  fi
  for svc in migrate ingest processor rideapi worker relay gateway simulator; do
    [ -f "cmd/$svc/main.go" ] || continue
    selected "$svc" || continue
    log "image ridematching/$svc:$IMAGE_TAG"
    "$CONTAINER" build --build-arg SERVICE="$svc" -t "ridematching/$svc:$IMAGE_TAG" .
    load_image "ridematching/$svc:$IMAGE_TAG"
  done
  if [ "$PANEL" = 1 ] && [ -f web/panel/Dockerfile ] && selected panel; then
    log "image ridematching/panel:$IMAGE_TAG"
    "$CONTAINER" build -t "ridematching/panel:$IMAGE_TAG" web/panel
    load_image "ridematching/panel:$IMAGE_TAG"
  fi
  if [ -n "$fp" ]; then printf '%s\n' "$fp" > "$stamp"; fi
}

# The OSRM graph is expensive to prepare (~16 min) but deterministic, so it is
# built into an image once and stays in the container runtime cache. The node
# id + image id stamp keeps the ~1 GB `kind load` from running again while the
# cluster and the image are unchanged.
osrm_stamp() { printf '%s/rm-osrm-image.stamp' "$(git rev-parse --git-dir)"; }

osrm_image() {
  local image="ridematching/osrm-data:$IMAGE_TAG" node img stamp
  need "$CONTAINER"
  OSRM_IMAGE_CHANGED=0
  if [ "$OSRM_DATA" = 1 ] || ! "$CONTAINER" image inspect "$image" >/dev/null 2>&1; then
    local args=()
    if [ -n "${OSRM_PBF_URL:-}" ]; then args+=(--build-arg "OSRM_PBF_URL=$OSRM_PBF_URL"); fi
    if [ -n "${OSRM_BBOX:-}" ]; then args+=(--build-arg "OSRM_BBOX=$OSRM_BBOX"); fi
    log "image $image (the first build runs the OSRM preparation)"
    "$CONTAINER" build -t "$image" ${args[@]+"${args[@]}"} deploy/osrm
    OSRM_IMAGE_CHANGED=1
  fi
  if ! kind get clusters 2>/dev/null | grep -qx "$KIND_CLUSTER"; then
    log "image $image built (cluster $KIND_CLUSTER not running: not loaded)"
    return
  fi
  node=$("$CONTAINER" inspect --format '{{.Id}}' "${KIND_CLUSTER}-control-plane" 2>/dev/null || echo unknown)
  img=$("$CONTAINER" image inspect --format '{{.Id}}' "$image" 2>/dev/null || echo unknown)
  stamp=$(osrm_stamp)
  if [ "$OSRM_IMAGE_CHANGED" = 0 ] && [ -f "$stamp" ] && [ "$(cat "$stamp")" = "$node $img" ]; then
    log "image $image already loaded in kind"
    return
  fi
  log "loading $image into kind"
  load_image "$image"
  printf '%s %s\n' "$node" "$img" > "$stamp"
  OSRM_IMAGE_CHANGED=1
}

helm_up() { # name chart namespace [helm flags...]
  local name=$1 chart=$2 ns=$3
  shift 3
  log "helm: $name ($chart)"
  helm upgrade --install "$name" "$chart" --namespace "$ns" "$@"
}

# Applies a Job and waits for it. If the manifest changed (immutable Job fields)
# or the previous run failed, the Job is replaced.
apply_job() { # file namespace name timeout
  local file=$1 ns=$2 name=$3 timeout=$4
  if ! kubectl apply -f "$file" >/dev/null 2>&1; then
    kubectl -n "$ns" delete "job/$name" --ignore-not-found --wait=true
    kubectl apply -f "$file"
  fi
  if [ -n "$(kubectl -n "$ns" get "job/$name" -o jsonpath='{.status.failed}' 2>/dev/null || true)" ]; then
    kubectl -n "$ns" delete "job/$name" --ignore-not-found --wait=true
    kubectl apply -f "$file"
  fi
  kubectl -n "$ns" wait --for=condition=complete "job/$name" --timeout="$timeout"
}

temporal() {
  if [ ! -f deploy/infra/temporal/values.yaml ]; then
    log "temporal: deploy/infra/temporal/values.yaml not found - skipping"
    return
  fi
  log "temporal"
  helm_up temporal temporal/temporal rm-infra --version 1.9.0 \
    -f deploy/infra/temporal/values.yaml --wait --timeout "${TEMPORAL_TIMEOUT:-15m}"

  # Registers RideStatus/PassengerID/DriverID/RideID in the namespace. The Job
  # is idempotent and runs again on every upgrade (a dev reset loses them).
  log "temporal search attributes"
  helm_up temporal-search-attributes deploy/infra/temporal/search-attributes rm-infra \
    --wait --timeout 5m
}

infra() {
  # kind has no default StorageClass. local-path-provisioner provides the
  # hostPath-backed local-path class that Prometheus, Tempo and Loki PVCs use.
  # It is published as an OCI chart (no Helm repo entry needed).
  log "local-path-provisioner (default StorageClass)"
  helm_up local-path-provisioner \
    oci://ghcr.io/rancher/local-path-provisioner/charts/local-path-provisioner \
    local-path-storage --version 0.0.39 --create-namespace \
    --set storageClass.defaultClass=true --wait --timeout "$HELM_TIMEOUT"

  log "traefik (ingress)"
  helm_up traefik traefik/traefik rm-infra --version 43.2.0 \
    -f deploy/infra/traefik/values.yaml --wait --timeout "$HELM_TIMEOUT"

  log "redpanda"
  helm_up redpanda redpanda/redpanda rm-infra --version 5.9.15 \
    -f deploy/infra/redpanda/values.yaml --wait --timeout "$HELM_TIMEOUT"

  log "redpanda topics"
  apply_job deploy/infra/redpanda/topics-job.yaml rm-infra redpanda-topics 10m

  log "cloudnative-pg"
  helm_up cnpg cnpg/cloudnative-pg rm-infra --version 0.30.0 --wait --timeout "$HELM_TIMEOUT"

  log "postgres (CloudNativePG, PostgreSQL 19)"
  kubectl apply -f deploy/infra/postgres/postgres.yaml
  kubectl -n rm-infra wait --for=condition=Ready cluster/postgres --timeout="$HELM_TIMEOUT"

  log "migrate"
  helm_up migrate deploy/infra/postgres/migrate rm \
    --set image.tag="$IMAGE_TAG" --wait --timeout 5m

  log "valkey"
  kubectl apply -f deploy/infra/valkey/valkey.yaml
  kubectl -n rm-infra rollout status deploy/valkey --timeout=5m

  temporal

  log "metrics-server"
  helm_up metrics-server metrics-server/metrics-server kube-system --version 3.13.1 \
    -f deploy/infra/keda/metrics-server-values.yaml --wait

  log "keda"
  helm_up keda kedacore/keda rm-infra --version 2.18.3 \
    -f deploy/infra/keda/values.yaml --wait --timeout "$HELM_TIMEOUT"

  log "scaling (ScaledObjects)"
  kubectl apply -f deploy/helm/scaling/processor.yaml -f deploy/helm/scaling/worker.yaml
}

observability() {
  # The chart's CRDs live in its crds/ sub-chart: Helm creates them before
  # rendering, but its REST mapper is built earlier, so the first install of a
  # fresh cluster fails with "no matches for kind Prometheus". Apply them first
  # and let Helm skip its own copy.
  local kps_version=96.2.1
  log "kube-prometheus-stack CRDs"
  # --server-side: the CRD manifests exceed the 262144-byte limit of the
  # client-side apply annotation.
  helm show crds prometheus-community/kube-prometheus-stack --version "$kps_version" \
    | kubectl apply --server-side -f -
  # The API server publishes new resources in discovery asynchronously and
  # Helm builds its REST mapper from it; without this wait, the install right
  # after the apply can still fail with "no matches for kind Prometheus".
  local i
  for i in $(seq 1 60); do
    kubectl get --raw /apis/monitoring.coreos.com/v1 >/dev/null 2>&1 && break
    sleep 1
  done

  log "kube-prometheus-stack"
  helm_up kps prometheus-community/kube-prometheus-stack rm-obs --version "$kps_version" \
    -f deploy/observability/kps-values.yaml --skip-crds --wait --timeout 15m

  log "tempo"
  helm_up tempo grafana-community/tempo rm-obs --version 3.2.2 \
    -f deploy/observability/tempo-values.yaml --wait --timeout "$HELM_TIMEOUT"

  log "otel-collector"
  helm_up otel-collector open-telemetry/opentelemetry-collector rm-obs --version 0.184.3 \
    -f deploy/observability/otel-collector-values.yaml --wait --timeout "$HELM_TIMEOUT"

  log "loki"
  helm_up loki grafana-community/loki rm-obs --version 22.0.1 \
    -f deploy/observability/loki-values.yaml --wait --timeout "$HELM_TIMEOUT"

  log "pyroscope"
  helm_up pyroscope grafana/pyroscope rm-obs --version 2.5.1 \
    -f deploy/observability/pyroscope-values.yaml --wait --timeout "$HELM_TIMEOUT"

  log "alloy"
  helm_up alloy grafana/alloy rm-obs --version 1.16.1 \
    -f deploy/observability/alloy-values.yaml --wait --timeout "$HELM_TIMEOUT"

  log "obs extras (monitors, dashboards, rules)"
  kubectl apply -f deploy/observability/monitors/

  local f name
  shopt -s nullglob
  for f in deploy/observability/dashboards/*.json; do
    name="rm-dashboard-$(basename "$f" .json | tr '[:upper:]' '[:lower:]' \
      | sed -e 's/[^a-z0-9]/-/g' -e 's/--*/-/g' -e 's/^-//' -e 's/-$//' | cut -c1-50)"
    kubectl create configmap "$name" -n rm-obs --from-file="$(basename "$f")=$f" \
      --dry-run=client -o yaml \
      | kubectl label --local -f - grafana_dashboard=1 -o yaml \
      | kubectl annotate --local -f - grafana_folder=ride-matching -o yaml \
      | kubectl apply -f -
  done
  for f in deploy/observability/rules/*.yaml; do
    kubectl apply -f "$f"
  done
  shopt -u nullglob
}

osrm_deploy() {
  if [ "$OSRM" != 1 ]; then
    log "osrm: skipped (OSRM=0)"
    return
  fi
  osrm_image
  log "osrm"
  # The manifest carries the default tag; render the configured IMAGE_TAG.
  sed "s|ridematching/osrm-data:dev|ridematching/osrm-data:$IMAGE_TAG|" deploy/osrm/osrm.yaml \
    | kubectl apply -f -
  if [ "$OSRM_IMAGE_CHANGED" = 1 ]; then
    kubectl -n rm rollout restart deploy/osrm
  fi
  kubectl -n rm rollout status deploy/osrm --timeout=5m
  # The graph used to be prepared into a PVC by a Job (I09); it now lives in
  # the image, so drop the leftovers of the old setup.
  if kubectl -n rm get pvc osrm-data >/dev/null 2>&1; then
    log "removing the old osrm-prep Job and osrm-data PVC (graph now in the image)"
    kubectl -n rm delete job osrm-prep --ignore-not-found
    kubectl -n rm delete pvc osrm-data --wait=false
    kubectl -n rm delete configmap osrm-scripts --ignore-not-found
  fi
}

# Applies the local Ingress objects (*.rm.local; hostnames printed by `hosts`).
ingress() {
  [ -f deploy/kind/ingress.yaml ] || return 0
  log "ingress (local hostnames)"
  kubectl apply -f deploy/kind/ingress.yaml
}

# A dependency is considered available when its Service (or release) exists.
dep_available() {
  case "$1" in
    redpanda)       kubectl -n rm-infra get svc redpanda >/dev/null 2>&1 ;;
    valkey)         kubectl -n rm-infra get svc valkey >/dev/null 2>&1 ;;
    postgres)       kubectl -n rm-infra get svc postgres >/dev/null 2>&1 ;;
    temporal)       kubectl -n rm-infra get svc temporal-frontend >/dev/null 2>&1 ;;
    osrm)           kubectl -n rm get svc osrm >/dev/null 2>&1 ;;
    *)              helm -n rm status "$1" >/dev/null 2>&1 ;;
  esac
}

service_deps() {
  case "$1" in
    ingest|gateway|relay) echo "redpanda" ;;
    processor)            echo "redpanda valkey postgres temporal" ;;
    rideapi|worker)       echo "temporal valkey postgres" ;;
    simulator)            echo "valkey redpanda osrm" ;;
    *)                    echo "" ;;
  esac
}

services() {
  local podmonitor=()
  if ! kubectl get crd podmonitors.monitoring.coreos.com >/dev/null 2>&1; then
    podmonitor=(--set podMonitor.enabled=false)
  fi

  local svc dep missing wait_args
  for svc in ingest gateway relay rideapi worker processor simulator; do
    [ -f "cmd/$svc/main.go" ] || continue
    selected "$svc" || continue
    missing=""
    for dep in $(service_deps "$svc"); do
      dep_available "$dep" || missing="$missing $dep"
    done
    wait_args=(--wait --timeout "$SERVICE_WAIT_TIMEOUT")
    if [ -n "$missing" ]; then
      warn "$svc: dependency not deployed:$missing - installing without --wait"
      wait_args=()
    fi
    helm_up "$svc" deploy/helm/service rm \
      -f deploy/helm/values/_common.yaml -f "deploy/helm/values/$svc.yaml" \
      --set image.tag="$IMAGE_TAG" \
      "${podmonitor[@]}" "${wait_args[@]}"
  done

  if [ "$PANEL" = 1 ] && [ -f web/panel/Dockerfile ] && selected panel; then
    helm_up panel deploy/helm/service rm -f deploy/helm/values/panel.yaml \
      --set image.tag="$IMAGE_TAG" --wait --timeout "$SERVICE_WAIT_TIMEOUT"
  fi
}

# kind load replaces the image behind the same tag, but Helm restarts nothing
# when only the image content changed: force a rollout and wait for it.
rollout() {
  local svc kind dep missing
  for svc in ingest gateway relay rideapi worker processor simulator panel; do
    selected "$svc" || continue
    if [ "$svc" = panel ] && [ "$PANEL" != 1 ]; then continue; fi
    helm -n rm status "$svc" >/dev/null 2>&1 || continue
    # The chart renders StatefulSets for services with stable identity (e.g.
    # gateway, simulator), Deployments for the rest.
    if kubectl -n rm get statefulset "$svc" >/dev/null 2>&1; then
      kind=statefulset
    else
      kind=deployment
    fi
    log "rollout $svc ($kind)"
    kubectl -n rm rollout restart "$kind/$svc"
    # Same rule as services(): without its dependencies the pod cannot become
    # ready, so restart it but do not fail waiting (e.g. simulator with OSRM=0).
    missing=""
    for dep in $(service_deps "$svc"); do
      dep_available "$dep" || missing="$missing $dep"
    done
    if [ -n "$missing" ]; then
      warn "$svc: dependency not deployed:$missing - not waiting for the rollout"
      continue
    fi
    kubectl -n rm rollout status "$kind/$svc" --timeout="$SERVICE_WAIT_TIMEOUT"
  done
}

# Rebuilds the images and updates the service releases on the running cluster.
# Infra and observability are left alone: use `make up` to add or change those.
deploy() {
  need kind
  need kubectl
  need helm
  local existed=0
  if kind get clusters 2>/dev/null | grep -qx "$KIND_CLUSTER"; then existed=1; fi
  cluster
  if [ "$IMAGES" = 0 ] && [ "$existed" = 0 ]; then
    warn "IMAGES=0 ignored: the cluster is new, building the images"
    IMAGES=1
  fi
  images
  services
  rollout
  ingress
  summary
}

summary() {
  cat <<EOF

Local environment is up (Helm only, no Tilt).
  make hosts                     one-time hosts entries for *.rm.local
  http://panel.rm.local:8000     panel (also ingest/rideapi/gateway/simulator/worker/osrm .rm.local)
  http://grafana.rm.local:8000   Grafana (admin/admin); also temporal/redpanda .rm.local
  localhost:15432                Postgres (NodePort)
  make forwards                  optional port-forwards (table in deploy/kind/README.md)
  kubectl -n rm get pods         services, panel, OSRM
  kubectl -n rm-infra get pods   Redpanda, Postgres, Valkey, KEDA, Traefik
  kubectl -n local-path-storage get pods   Local Path Provisioner (default StorageClass)
  kubectl -n rm-obs get pods     Prometheus, Grafana, Alertmanager, Tempo, OTel Collector, Loki, Pyroscope, Alloy
EOF
}

up() {
  need kind
  need kubectl
  need helm
  local existed=0
  if kind get clusters 2>/dev/null | grep -qx "$KIND_CLUSTER"; then existed=1; fi
  cluster
  log "namespaces and dev secret"
  kubectl apply -f deploy/kind/namespaces.yaml
  kubectl apply -f deploy/helm/secrets/rm-dev.yaml
  repos
  if [ "$IMAGES" = 0 ] && [ "$existed" = 0 ]; then
    warn "IMAGES=0 ignored: the cluster is new, building the images"
    IMAGES=1
  fi
  images
  infra
  observability
  osrm_deploy
  services
  # On an existing cluster the services were already running: roll them so the
  # pods pick up the images that were just loaded.
  if [ "$existed" = 1 ]; then rollout; fi
  ingress
  summary
}

down() {
  if kind get clusters 2>/dev/null | grep -qx "$KIND_CLUSTER"; then
    log "uninstalling releases"
    local rel
    for rel in panel simulator processor worker rideapi relay gateway ingest migrate temporal; do
      helm -n rm uninstall "$rel" 2>/dev/null || true
    done
    for rel in traefik keda redpanda cnpg temporal-search-attributes; do
      helm -n rm-infra uninstall "$rel" 2>/dev/null || true
    done
    helm -n local-path-storage uninstall local-path-provisioner 2>/dev/null || true
    for rel in alloy pyroscope loki otel-collector tempo kps; do
      helm -n rm-obs uninstall "$rel" 2>/dev/null || true
    done
    helm -n kube-system uninstall metrics-server 2>/dev/null || true

    # --wait=false: the kind cluster is deleted right after, so nothing here
    # should block waiting for pods to terminate.
    log "removing manifests"
    kubectl delete -f deploy/infra/postgres/postgres.yaml --ignore-not-found --wait=false 2>/dev/null || true
    kubectl delete -f deploy/osrm --ignore-not-found --wait=false 2>/dev/null || true
    kubectl delete -f deploy/infra/redpanda/topics-job.yaml --ignore-not-found --wait=false 2>/dev/null || true
    kubectl delete -f deploy/helm/scaling/processor.yaml -f deploy/helm/scaling/worker.yaml --ignore-not-found --wait=false 2>/dev/null || true
    kubectl delete -f deploy/kind/ingress.yaml --ignore-not-found --wait=false 2>/dev/null || true
    kubectl delete -f deploy/infra/valkey/valkey.yaml --ignore-not-found --wait=false 2>/dev/null || true
  fi
  log "deleting kind cluster $KIND_CLUSTER"
  kind delete cluster --name "$KIND_CLUSTER"
}

# Port-forwards for the local access table (deploy/kind/README.md).
FORWARD_ENTRIES=(
  "rm-infra redpanda-console 8080 8080"
  "rm-infra temporal-web 8233 8080"
  "rm-obs   kps-grafana 3001 80"
  "rm-obs   kps-alertmanager 9093 9093"
  "rm-obs   pyroscope   4040 4040"
  "rm       osrm        5000 5000"
  "rm       ingest      18081 8080"
  "rm       rideapi     18082 8080"
  "rm       gateway     18083 8080"
  "rm       simulator   18084 8080"
  "rm       worker      18085 9090"
  "rm       panel       3000 3000"
)

# Port-forwards every local-access entry. Each tunnel is supervised and
# restarts when its pod is replaced by a rollout (kubectl port-forward dies
# with the pod it points at). Ctrl+C stops all of them.
forwards() {
  need kubectl
  local ns svc lport rport entry pids=()
  cleanup() {
    local pid
    for pid in "${pids[@]:-}"; do
      kill "$pid" 2>/dev/null || true
    done
  }
  trap cleanup EXIT INT TERM
  for entry in "${FORWARD_ENTRIES[@]}"; do
    read -r ns svc lport rport <<< "$entry"
    if ! kubectl -n "$ns" get "svc/$svc" >/dev/null 2>&1; then
      printf 'skip  %-12s (Service %s/%s not found)\n' "$svc" "$ns" "$svc"
      continue
    fi
    printf 'open  %-12s localhost:%s -> %s/%s:%s\n' "$svc" "$lport" "$ns" "$svc" "$rport"
    (
      pf=0
      trap 'kill "$pf" 2>/dev/null; exit 0' INT TERM
      while true; do
        kubectl -n "$ns" port-forward "svc/$svc" "$lport:$rport" >/dev/null 2>&1 &
        pf=$!
        wait "$pf"
        sleep 1
      done
    ) &
    pids+=("$!")
  done
  if [ ${#pids[@]} -eq 0 ]; then
    echo "nothing to forward: the cluster is not up" >&2
    exit 1
  fi
  echo "Ctrl+C to stop."
  wait
}

# Prints the hosts entries for the Ingress hostnames (deploy/kind/ingress.yaml).
hosts() {
  local names line
  names=$(sed -n 's/^ *- host: *//p' deploy/kind/ingress.yaml | sort -u | tr '\n' ' ' | sed 's/ $//')
  line="127.0.0.1 $names"
  cat <<EOF
Add this line to your hosts file (administrator/sudo needed):

  $line

Windows (PowerShell as Administrator):
  Add-Content -Path "\$env:SystemRoot\System32\drivers\etc\hosts" -Value "$line"

Linux/macOS:
  echo "$line" | sudo tee -a /etc/hosts

Then open e.g. http://panel.rm.local:8000 or http://grafana.rm.local:8000.
EOF
}

case "${1:-}" in
  cluster)  cluster ;;
  up)       up ;;
  deploy)   deploy ;;
  down)     down ;;
  images)   images ;;
  osrm-image)
    osrm_image
    if [ "$OSRM_IMAGE_CHANGED" = 1 ] && kubectl -n rm get deploy/osrm >/dev/null 2>&1; then
      kubectl -n rm rollout restart deploy/osrm
      kubectl -n rm rollout status deploy/osrm --timeout=5m
    fi
    ;;
  repos)    repos ;;
  forwards) forwards ;;
  hosts)    hosts ;;
  *)
    echo "usage: $0 <cluster|up|deploy|down|images|repos|forwards|hosts>" >&2
    exit 2
    ;;
esac
