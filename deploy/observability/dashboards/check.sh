#!/usr/bin/env bash
# Validates the Grafana dashboards of this directory and keeps metrics.txt in
# sync with the rm_* metrics their PromQL uses.
#
# For every *.json:
#   - valid JSON;
#   - uid starts with "rm-" and is unique across the dashboards;
#   - id is null (no numeric id exported from an instance);
#   - every datasource uid is prometheus, ${datasource}, tempo or loki (the
#     built-in "-- Grafana --" annotation datasource is ignored);
#   - every rm_* metric used in an expression is listed in metrics.txt.
set -euo pipefail
cd "$(dirname "$0")"

command -v jq >/dev/null 2>&1 || { echo "jq is required" >&2; exit 1; }

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT
: > "$tmpdir/uids"
: > "$tmpdir/metrics"

for f in ./*.json; do
  [ -e "$f" ] || continue
  jq empty "$f"

  uid="$(jq -r '.uid // ""' "$f")"
  case "$uid" in
    rm-*) ;;
    *) echo "$f: uid must start with rm- (got '$uid')" >&2; exit 1 ;;
  esac
  if grep -qxF "$uid" "$tmpdir/uids"; then
    echo "$f: duplicated uid '$uid'" >&2
    exit 1
  fi
  printf '%s\n' "$uid" >> "$tmpdir/uids"

  if [ "$(jq -r '.id' "$f")" != "null" ]; then
    echo "$f: id must be null" >&2
    exit 1
  fi

  bad_ds="$(jq -r '.. | objects | select(has("datasource")) | .datasource | select(type == "object" and .type != "grafana") | .uid // empty' "$f" \
    | sort -u | grep -Ev '^(prometheus|\$\{datasource\}|tempo|loki)$' || true)"
  if [ -n "$bad_ds" ]; then
    echo "$f: unexpected datasource uid(s):" >&2
    printf '  %s\n' $bad_ds >&2
    exit 1
  fi

  jq -r '.. | objects | select(has("expr")) | .expr' "$f" \
    | grep -oE 'rm_[a-z0-9_]+' >> "$tmpdir/metrics" || true
done

sort -u "$tmpdir/metrics" > "$tmpdir/metrics.sorted"
if ! diff -u metrics.txt "$tmpdir/metrics.sorted"; then
  echo "metrics.txt is out of date: update it with the list above" >&2
  exit 1
fi
echo "dashboards OK ($(wc -l < "$tmpdir/metrics.sorted") metrics used)"