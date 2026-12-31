# ---------- Stage 1: build the React/Vite frontend ----------
FROM node:23-alpine AS web-build
WORKDIR /src/web

# Install dependencies first for better layer caching.
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund

COPY web/ ./
RUN npm run build

# ---------- Stage 2: build the Go static binary (embeds the frontend) ----------
FROM golang:1.25-alpine AS go-build
WORKDIR /src

# Pure-Go SQLite (modernc.org/sqlite) needs no cgo; we still force a static link.
ENV CGO_ENABLED=0 \
    GOTOOLCHAIN=local

# Module proxy: defaults to goproxy.cn (the x99 host is in mainland China and
# proxy.golang.org is unreachable there). Override with
# `docker build --build-arg GOPROXY=https://proxy.golang.org,direct .`
ARG GOPROXY=https://goproxy.cn,direct
ENV GOPROXY=${GOPROXY}

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
# Populate the embed directory with the freshly built frontend.
RUN rm -rf internal/web/dist && mkdir -p internal/web/dist
COPY --from=web-build /src/web/dist/ ./internal/web/dist/

# Build metadata: the repository-root VERSION file is the single source of
# truth. VERSION defaults to its content (override with --build-arg VERSION=
# only when needed); GIT_SHA is optional and CI passes the full commit sha,
# making /api/health and /api/system report "<VERSION>+<GIT_SHA>" — the same
# string encoded in the image's sha tag. Plain local `docker build` /
# `docker compose build` leave GIT_SHA empty, so the binary reports the bare
# VERSION (e.g. "0.4.0").
ARG VERSION=
ARG GIT_SHA=
COPY VERSION ./VERSION
RUN set -e; \
    v="${VERSION}"; \
    if [ -z "$v" ]; then v="$(tr -d '[:space:]' < VERSION)"; fi; \
    if [ -z "$v" ]; then echo "VERSION file is empty" >&2; exit 1; fi; \
    full="$v"; \
    if [ -n "$GIT_SHA" ]; then full="${v}+${GIT_SHA}"; fi; \
    echo "building lantern version ${full}"; \
    CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath \
        -ldflags="-s -w -X 'main.version=${full}'" \
        -o /out/lantern ./cmd/lantern \
    && mkdir -p /out/data

# ---------- Stage 3: minimal runtime image ----------
# Runs as root on purpose: raw AF_PACKET (ARP) and raw ICMP sockets need
# CAP_NET_RAW, and Phase 0 validated root + cap_add: [NET_RAW] inside this
# container (no privileged mode, no NET_ADMIN needed). The /data volume is
# owned by root accordingly.
FROM gcr.io/distroless/static-debian12:latest
WORKDIR /app

COPY --from=go-build /out/lantern /app/lantern
COPY --from=go-build /out/data /data

# Default port 18080: 80/443 (traefik) and 2080 (totoro-panel) are occupied on
# x99; 18080 was verified free in Phase 0. Override with LANTERN_ADDR.
ENV LANTERN_ADDR=":18080" \
    LANTERN_DB="/data/lantern.db" \
    LANTERN_DATA_DIR="/data" \
    LANTERN_PROBE_INTERVAL="45s" \
    LANTERN_PROBE_TIMEOUT="1s" \
    LANTERN_SCAN_WINDOW="3s" \
    LANTERN_SCAN_INTERVAL="1h" \
    LANTERN_FAST_PROBE_INTERVAL="5s" \
    LANTERN_RECENT_OFFLINE_WINDOW="5m" \
    LANTERN_PROBE_PORTS="80,443,22,445,62078" \
    LANTERN_UPNP_INTERVAL="60s" \
    LANTERN_PUBLIC_IP_INTERVAL="60s" \
    LANTERN_TAILSCALE="auto" \
    LANTERN_TAILSCALE_SOCKET="/var/run/tailscale/tailscaled.sock" \
    LANTERN_TAILSCALE_REFRESH="60s" \
    LANTERN_TAILSCALE_WATCH="on" \
    LANTERN_HEALTH_INTERVAL="60s" \
    LANTERN_HEALTH_MAX_TARGETS="8" \
    LANTERN_METRICS_RETENTION="168h" \
    LANTERN_DNS_INTERVAL="300s" \
    LANTERN_DNS_DOMAINS="www.baidu.com,goproxy.cn,github.com,registry-1.docker.io" \
    LANTERN_DNS_RETENTION="720h" \
    LANTERN_SPEED_INTERVAL="1800s" \
    LANTERN_SPEED_URL="http://mirrors.aliyun.com/ubuntu/ls-lR.gz" \
    LANTERN_SPEED_BYTES="5000000" \
    LANTERN_SPEED_TIMEOUT="20s" \
    LANTERN_IPV6_INTERVAL="600s" \
    LANTERN_IPV6_RETENTION="720h"

EXPOSE 18080
VOLUME ["/data"]

ENTRYPOINT ["/app/lantern"]
