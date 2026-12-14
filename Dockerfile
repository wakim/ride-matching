# syntax=docker/dockerfile:1.7
FROM golang:1.27-bookworm AS build

ARG SERVICE
WORKDIR /src

# Dependency layer: reused across builds and across SERVICE values until
# go.mod/go.sum change. The cache mount keeps downloaded modules between
# builds even when this layer is invalidated.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

# Copy only what `go build ./cmd/<service>` can reference (including the
# go:embed assets in db/ and schemas/). Ordered least- to most-frequently
# changed so edits in one directory leave the others cached.
COPY schemas ./schemas
COPY db ./db
COPY internal ./internal
COPY cmd ./cmd

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    test -n "$SERVICE" || { echo "build-arg SERVICE required" >&2; exit 1; }; \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/${SERVICE}

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]
