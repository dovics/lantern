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

RUN go build -trimpath -ldflags="-s -w" -o /out/lantern ./cmd/lantern \
    && mkdir -p /out/data \
    && chown 65532:65532 /out/data

# ---------- Stage 3: minimal runtime image ----------
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app

COPY --from=go-build /out/lantern /app/lantern
COPY --from=go-build --chown=65532:65532 /out/data /data

ENV LANTERN_ADDR=":8080" \
    LANTERN_DB="/data/lantern.db" \
    LANTERN_DATA_DIR="/data"

# Default port 8080 (configurable via LANTERN_ADDR to avoid 80/443 conflicts).
EXPOSE 8080
VOLUME ["/data"]

USER nonroot:nonroot
ENTRYPOINT ["/app/lantern"]
