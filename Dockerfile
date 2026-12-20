# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM oven/bun:1 AS web
WORKDIR /src/web
COPY web/package.json web/bun.lock ./
RUN --mount=type=cache,target=/root/.bun/install/cache bun install --frozen-lockfile
COPY web/ ./
RUN bun run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS go
ARG VERSION=0.1.0
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG TARGETARCH
ENV CGO_ENABLED=0 GOOS=linux
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    LDF="-s -w -X github.com/johannSo/ai-head/internal/version.Version=${VERSION}"; \
    mkdir -p /out/bin; \
    GOARCH=${TARGETARCH:-amd64} go build -ldflags "$LDF" -o /out/aihead-server ./cmd/aihead-server; \
    for arch in amd64 arm64; do \
      GOARCH=$arch go build -ldflags "$LDF" -o /out/bin/aihead-linux-$arch ./cmd/aihead; \
    done

FROM ghcr.io/astral-sh/uv:0.9 AS uv

FROM node:24-bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends git ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=uv /uv /uvx /usr/local/bin/
RUN useradd --uid 10001 --no-create-home --home-dir /data/home --shell /usr/sbin/nologin aihead \
    && mkdir -p /data/home /data/cliproxy && chown -R aihead:aihead /data
COPY --from=go /out/aihead-server /app/aihead-server
COPY --from=go /out/bin /app/bin
ENV AIHEAD_ADDR=:8080 AIHEAD_DATA=/data AIHEAD_BIN_DIR=/app/bin HOME=/data/home
USER aihead
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/app/aihead-server", "healthcheck"]
ENTRYPOINT ["/app/aihead-server"]
