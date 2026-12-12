#!/usr/bin/env bash
# Smoke test do OSRM com o mapa do Rio. Uso: bash smoke.sh (com o port-forward 5000 ativo).
set -euo pipefail

BASE="${BASE:-http://localhost:5000}"

# Centro -> Copacabana (lng,lat)
curl -fsS "$BASE/route/v1/driving/-43.1780,-22.9035;-43.1822,-22.9711?overview=false" \
  | jq -e '.code == "Ok" and .routes[0].distance > 5000 and .routes[0].distance < 15000'
# Barra -> Galeao (rota longa, cruza a cidade)
curl -fsS "$BASE/route/v1/driving/-43.3659,-23.0004;-43.2506,-22.8100?overview=false" \
  | jq -e '.code == "Ok" and .routes[0].distance > 20000'
# nearest em Copacabana encaixa em ate 200 m
curl -fsS "$BASE/nearest/v1/driving/-43.1822,-22.9711?number=1" \
  | jq -e '.code == "Ok" and .waypoints[0].distance < 200'
# ponto fora da bbox (Sao Paulo): sem raio o OSRM encaixa na estrada mais proxima do Rio
# (~300 km) e devolve uma rota de distancia zero; com radiuses o snap falha (NoSegment)
curl -sS "$BASE/route/v1/driving/-46.63,-23.55;-46.60,-23.56?radiuses=1000;1000" | jq -e '.code != "Ok"'
echo "osrm smoke OK"
