# Prepared OSRM graph (Rio bbox) as an image.
#
# The preparation (download of the OSM extract, clip, osrm-extract,
# osrm-partition, osrm-customize) is expensive but deterministic, so it runs at
# image build time and stays in the container runtime cache: recreating the
# kind cluster only costs a `kind load`. `make up` builds this image when it is
# missing; `make osrm-image OSRM_DATA=1` forces a rebuild.
#
# Default source: BBBike's Rio extract (~37 MiB), which covers the hotspot
# areas the simulator uses. For the whole Rio bbox pass the Geofabrik
# South-East extract with --build-arg OSRM_PBF_URL=... (see README.md).
#
# The clip runs on bookworm: the osrm-backend image is Debian 11 (bullseye) and
# its apt repositories no longer install cleanly. The graph processing only
# needs the OSRM binaries, which are already in the osrm image.
FROM debian:bookworm-slim AS clip

ARG OSRM_PBF_URL=https://download.bbbike.org/osm/bbbike/RiodeJaneiro/RiodeJaneiro.osm.pbf
ARG OSRM_BBOX=-43.80,-23.08,-43.09,-22.74

WORKDIR /data
COPY prep.sh /scripts/prep.sh
# The extract lives in a cache mount: a failed or repeated build resumes it
# instead of downloading it again.
RUN --mount=type=cache,target=/root/.cache/osrm \
    chmod 0755 /scripts/prep.sh \
 && OSRM_DOWNLOAD_DIR=/root/.cache/osrm \
    OSRM_PBF_URL="$OSRM_PBF_URL" OSRM_BBOX="$OSRM_BBOX" /scripts/prep.sh clip

FROM ghcr.io/project-osrm/osrm-backend:v5.27.1

WORKDIR /data
COPY --from=clip /data/rio.osm.pbf /data/rio.osm.pbf
COPY --from=clip /data/CLIPPED /data/CLIPPED
COPY prep.sh /scripts/prep.sh
RUN chmod 0755 /scripts/prep.sh && /scripts/prep.sh osrm
