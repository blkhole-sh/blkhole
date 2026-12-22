# syntax=docker/dockerfile:1

# =============================================================================
# Stage 1: Build Frontend (SolidJS)
# =============================================================================
FROM --platform=$BUILDPLATFORM oven/bun:1.5.0 AS web

WORKDIR /app/web

# Copy dependencies first for better layer caching
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile

# Build static frontend assets into /app/static
COPY web/ ./
RUN bun run build

# =============================================================================
# Stage 2: Build Backend (Pure Go, CGO_ENABLED=0)
# =============================================================================
FROM --platform=$BUILDPLATFORM golang:1.26.10 AS builder

ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /app

# Copy dependencies first for better layer caching
COPY go.mod go.sum ./
RUN go mod download

# Copy source and built frontend assets
COPY . .
COPY --from=web /app/static ./static

# 100% Pure Go static build (no CGO/SQLite)
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -ldflags='-s -w' -trimpath -o /app/blkhole .

# =============================================================================
# Stage 3: Fetch Pinned Standalone DuckDB CLI (for duckdb & full targets)
# =============================================================================
FROM debian:bookworm-slim AS duckdb-fetch

ARG TARGETARCH
ARG DUCKDB_VERSION=v2.0.1
ARG DUCKDB_SHA256_AMD64=b676268be4d39e4e41a904442c9796c9914e645cc085c7505f048f2c992b5eca
ARG DUCKDB_SHA256_ARM64=84e37891fcc45c887e30220f51a4914995cd8174139e87f8efd311ac83c956a7

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl && \
    rm -rf /var/lib/apt/lists/* && \
    case "${TARGETARCH}" in \
      amd64) EXPECTED_SHA="${DUCKDB_SHA256_AMD64}" ;; \
      arm64) EXPECTED_SHA="${DUCKDB_SHA256_ARM64}" ;; \
      *) echo "Unsupported TARGETARCH: ${TARGETARCH}" >&2; exit 1 ;; \
    esac && \
    curl -fsSL "https://github.com/duckdb/duckdb/releases/download/${DUCKDB_VERSION}/duckdb-cli-linux-${TARGETARCH}.tar.gz" \
      -o /tmp/duckdb.tar.gz && \
    echo "${EXPECTED_SHA}  /tmp/duckdb.tar.gz" | sha256sum -c - && \
    tar -xzf /tmp/duckdb.tar.gz -C /usr/local/bin duckdb && \
    chmod 0755 /usr/local/bin/duckdb && \
    rm -f /tmp/duckdb.tar.gz

# =============================================================================
# Target 1: minimal (Pure Go static distroless, Pure-Go get_logs/get_stats)
# =============================================================================
# hadolint ignore=DL3006
FROM gcr.io/distroless/static-debian13 AS minimal

COPY --from=builder /app/blkhole /blkhole

ENV BLKHOLE_DATA_DIR=/data
ENV BLKHOLE_SOCKET=/tmp/blkhole.sock

EXPOSE 80 443/tcp 8080 853/tcp 853/udp
VOLUME /data

ENTRYPOINT ["/blkhole"]
CMD ["serve"]

# =============================================================================
# Target 2: unbound (blkhole + local Unbound recursive DNS resolver)
# =============================================================================
FROM debian:bookworm-slim AS unbound

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
      tini \
      unbound \
      ca-certificates \
      dns-root-data && \
    rm -rf /var/lib/apt/lists/*

COPY --from=builder /app/blkhole /blkhole

RUN <<'EOF'
mkdir -p /app /data

cat > /etc/unbound/unbound.conf <<'UNBOUNDCONF'
server:
    interface: 127.0.0.1
    port: 5353
    do-ip4: yes
    do-udp: yes
    do-tcp: yes
    hide-identity: yes
    hide-version: yes
    access-control: 127.0.0.0/8 allow
    root-hints: /usr/share/dns/root.hints
UNBOUNDCONF

cat > /app/start.sh <<'STARTSCRIPT'
#!/bin/sh
set -e

UNBOUND_PID=""
BLKHOLE_PID=""

cleanup() {
    [ -n "$BLKHOLE_PID" ] && kill "$BLKHOLE_PID" 2>/dev/null || true
    [ -n "$UNBOUND_PID" ] && kill "$UNBOUND_PID" 2>/dev/null || true
    wait 2>/dev/null || true
}
trap 'cleanup; exit 0' TERM INT
# Catch HUP as a no-op (not SIG_IGN) so children keep default signal handling
# while `docker kill -s HUP` via tini -g reloads blkhole without stopping supervision.
trap ':' HUP

unbound -d -c /etc/unbound/unbound.conf &
UNBOUND_PID=$!

# Brief grace period for Unbound to bind 127.0.0.1:5353 before blkhole starts
sleep 1 || true
if ! kill -0 "$UNBOUND_PID" 2>/dev/null; then
    echo "unbound failed to start" >&2
    exit 1
fi

if [ "$#" -gt 0 ] && [ "$1" = "serve" ]; then
    shift
fi

/blkhole serve "$@" &
BLKHOLE_PID=$!

# Supervise both Unbound and blkhole; exit non-zero if Unbound dies so Docker
# restart policies recover the container instead of serving SERVFAIL indefinitely.
STATUS=0
while true; do
    if ! kill -0 "$BLKHOLE_PID" 2>/dev/null; then
        wait "$BLKHOLE_PID" || STATUS=$?
        break
    fi
    if ! kill -0 "$UNBOUND_PID" 2>/dev/null; then
        echo "unbound exited unexpectedly" >&2
        wait "$UNBOUND_PID" || true
        STATUS=1
        break
    fi
    sleep 1 || true
done

cleanup
exit "$STATUS"
STARTSCRIPT

chmod 0755 /app/start.sh
EOF

ENV BLKHOLE_DATA_DIR=/data
ENV BLKHOLE_SOCKET=/tmp/blkhole.sock
ENV BLKHOLE_UPSTREAM=127.0.0.1:5353

EXPOSE 80 443/tcp 8080 853/tcp 853/udp
VOLUME /data

ENTRYPOINT ["/usr/bin/tini", "-g", "--", "/app/start.sh"]
CMD ["serve"]

# =============================================================================
# Target 3: full (blkhole + Unbound recursive resolver + DuckDB SQL analytics)
# =============================================================================
FROM unbound AS full

COPY --from=duckdb-fetch /usr/local/bin/duckdb /usr/local/bin/duckdb

# =============================================================================
# Target 4 (Default): duckdb (distroless cc + blkhole + DuckDB SQL analytics)
# =============================================================================
# hadolint ignore=DL3006
FROM gcr.io/distroless/cc-debian13 AS duckdb

COPY --from=builder /app/blkhole /blkhole
COPY --from=duckdb-fetch /usr/local/bin/duckdb /usr/local/bin/duckdb

ENV BLKHOLE_DATA_DIR=/data
ENV BLKHOLE_SOCKET=/tmp/blkhole.sock

EXPOSE 80 443/tcp 8080 853/tcp 853/udp
VOLUME /data

ENTRYPOINT ["/blkhole"]
CMD ["serve"]
