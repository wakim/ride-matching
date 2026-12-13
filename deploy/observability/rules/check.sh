#!/usr/bin/env bash
# Validates the PrometheusRule and runs its promtool unit tests.
#
# promtool does not understand the PrometheusRule CRD, so yq extracts .spec
# into a temporary rule file and the rule_files line of the test is rewritten
# to point at it.
set -euo pipefail
cd "$(dirname "$0")"

for cmd in promtool yq; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "$cmd is required (Prometheus promtool and yq)." >&2
    echo "Without promtool locally you can run it with:" >&2
    echo "  docker run --rm -v \"$PWD\":/work -w /work prom/prometheus --entrypoint promtool" >&2
    exit 1
  fi
done

rules_tmp="$PWD/.rules.generated.$$.yaml"
test_tmp="$PWD/.test.generated.$$.yaml"
trap 'rm -f "$rules_tmp" "$test_tmp"' EXIT

yq '.spec' ride-matching.yaml > "$rules_tmp"
promtool check rules "$rules_tmp"

# The rule_files entry of the test is a multi-line list: replace the key and
# drop its items.
awk -v rf="rule_files: ['$rules_tmp']" '
  /^rule_files:/ { print rf; skip = 1; next }
  skip && /^[[:space:]]+- / { next }
  { skip = 0; print }
' tests/ride-matching.test.yaml > "$test_tmp"
promtool test rules "$test_tmp"

echo "rules OK"