#!/usr/bin/env bash
# Lint + render every service values file and validate the manifests.
# Usage: deploy/helm/test.sh   (from anywhere; kubeconform must be on PATH)
set -euo pipefail

cd "$(dirname "$0")"

CHART=service
GO_SERVICES=(ingest processor rideapi worker relay gateway simulator)
KUBECONFORM_ARGS=(-strict -ignore-missing-schemas -summary)

command -v helm >/dev/null || { echo "helm not found" >&2; exit 1; }
command -v kubeconform >/dev/null || { echo "kubeconform not found" >&2; exit 1; }

for s in "${GO_SERVICES[@]}"; do
  echo "==> $s"
  helm lint "$CHART" -f values/_common.yaml -f "values/$s.yaml"
  helm template "$s" "$CHART" -n rm -f values/_common.yaml -f "values/$s.yaml" \
    | kubeconform "${KUBECONFORM_ARGS[@]}"
done

echo "==> panel"
helm lint "$CHART" -f values/panel.yaml
helm template panel "$CHART" -n rm -f values/panel.yaml \
  | kubeconform "${KUBECONFORM_ARGS[@]}"

echo "==> simulator with replicas=3 (SIM_REPLICAS must follow)"
sim=$(helm template simulator "$CHART" -n rm -f values/_common.yaml -f values/simulator.yaml --set replicas=3)
printf '%s\n' "$sim" | grep -A1 'name: SIM_REPLICAS' | grep -q 'value: "3"' \
  || { echo "SIM_REPLICAS did not follow replicas" >&2; exit 1; }

echo "==> hpa.enabled + manageReplicas must fail"
if helm template bad "$CHART" -f values/_common.yaml -f values/ingest.yaml \
     --set hpa.enabled=true --set manageReplicas=true >/dev/null 2>&1; then
  echo "expected the template to fail when hpa.enabled and manageReplicas are both true" >&2
  exit 1
fi

echo "All checks passed."
