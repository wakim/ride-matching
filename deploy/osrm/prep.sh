#!/bin/sh
# Prepara o grafo do OSRM da imagem ridematching/osrm-data.
# Roda no build da imagem (deploy/osrm/Dockerfile): baixa o extrato, recorta pelo
# bbox do Rio e preprocessa com MLD.
# O download fica em OSRM_DOWNLOAD_DIR (um cache mount no build): um build
# interrompido ou repetido retoma o arquivo em vez de baixar de novo.
set -eu
cd /data
DL=${OSRM_DOWNLOAD_DIR:-/data}
PBF=$DL/extract.osm.pbf

if [ -f READY ] && grep -q "bbox=" READY; then
  echo "already prepared:"
  cat READY
  exit 0
fi

case "${1:-}" in
  clip)
    # apt pode travar numa conexao morta com o mirror; timeout + retry resolve
    apt_retry() {
      n=0
      until "$@"; do
        n=$((n + 1))
        [ "$n" -ge 3 ] && return 1
        echo "apt falhou, tentando de novo ($n)" >&2
      done
    }
    APT_OPTS="-o Acquire::http::Timeout=30 -o Acquire::Retries=3"
    apt_retry timeout 180 apt-get $APT_OPTS update -qq
    apt_retry timeout 180 apt-get $APT_OPTS install -y -qq osmctools curl ca-certificates >/dev/null
    # baixa para .part e so promove quando terminou (download interrompido nao vira arquivo valido)
    mkdir -p "$DL"
    if [ ! -s "$PBF" ]; then
      # -C -: retoma o .part de uma tentativa anterior
      curl -fL --retry 5 -C - -o "$PBF.part" "$OSRM_PBF_URL" || {
        rc=$?
        # 22/33: range nao satisfazivel, o .part ja esta completo
        [ "$rc" = 22 ] || [ "$rc" = 33 ] || exit "$rc"
      }
      mv "$PBF.part" "$PBF"
    fi
    ls -lh "$PBF"
    osmconvert "$PBF" -b="$OSRM_BBOX" --complete-ways -o=rio.osm.pbf
    ls -lh rio.osm.pbf
    # sem diretorio de cache o extrato nao pode sobrar na imagem final
    if [ "$DL" = /data ]; then rm -f "$PBF"; fi
    echo "bbox=$OSRM_BBOX" > CLIPPED
    ;;
  osrm)
    [ -s rio.osm.pbf ] || { echo "rio.osm.pbf ausente" >&2; exit 1; }
    osrm-extract -p /opt/car.lua rio.osm.pbf
    osrm-partition rio.osrm
    osrm-customize rio.osrm
    {
      cat CLIPPED
      echo "profile=car algo=mld"
      date -u +%FT%TZ
    } > READY
    cat READY
    ;;
  *)
    echo "uso: $0 clip|osrm" >&2
    exit 2
    ;;
esac
