# syntax=docker/dockerfile:1

FROM golang:1.22-bookworm AS builder

WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal

ARG TARGETOS=linux
ARG TARGETARCH=amd64

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/agy-acp-proxy ./cmd/agy-acp-proxy

# -----------------------------------------------------------------------------
# Variant 1: slim (no bundled agy binary; mount host agy binary only)
# -----------------------------------------------------------------------------
FROM debian:bookworm-slim AS slim

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    tzdata \
  && rm -rf /var/lib/apt/lists/*

WORKDIR /data
COPY --from=builder /out/agy-acp-proxy /usr/local/bin/agy-acp-proxy
COPY config.example.json /app/config.example.json
COPY deploy/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/agy-acp-proxy /usr/local/bin/docker-entrypoint.sh

ENV HOME=/root \
    PATH=/root/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    AGY_LISTEN=0.0.0.0:8318 \
    AGY_SESSION_STORE=/data/sessions.json \
    AGY_ISOLATED_DATA_DIR=/data/agy-isolated

EXPOSE 8318
VOLUME ["/data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=25s --retries=3 \
  CMD curl -fsS http://127.0.0.1:8318/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]

# -----------------------------------------------------------------------------
# Variant 2: full (bundles Antigravity CLI `agy` inside the image)
# -----------------------------------------------------------------------------
FROM slim AS full

RUN apt-get update && apt-get install -y --no-install-recommends \
    bash \
  && curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- -d /usr/local/bin \
  && test -x /usr/local/bin/agy \
  && rm -rf /var/lib/apt/lists/*
