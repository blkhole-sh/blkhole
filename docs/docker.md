# Docker Deployment Guide

blkhole ships a single Pure-Go (`CGO_ENABLED=0`) multi-stage `Dockerfile` with four named targets so you can choose the exact trade-off between image size, local recursive DNS (`unbound`), and ad-hoc SQL analytics (`duckdb`).

## Image Targets

| Target | Base Image | Includes | Best For |
|---|---|---|---|
| `duckdb` *(default)* | `gcr.io/distroless/cc-debian13` | `blkhole` + pinned `duckdb` CLI | Most deployments: full MCP `query_logs` SQL analytics, no shell |
| `minimal` | `gcr.io/distroless/static-debian13` | `blkhole` only | Smallest possible Pure-Go image (`get_logs` / `get_stats` work; `query_logs` disabled) |
| `unbound` | `debian:bookworm-slim` | `blkhole` + `tini` + `unbound` | Self-contained recursive DNS without third-party upstream (no `duckdb`) |
| `full` | `debian:bookworm-slim` | `blkhole` + `tini` + `unbound` + `duckdb` | Full self-contained recursive DNS + DuckDB SQL analytics |

Build any target explicitly (plain `docker build .` builds the default `duckdb` target):

```sh
docker build -t blkhole:duckdb .
docker build --target minimal -t blkhole:minimal .
docker build --target unbound -t blkhole:unbound .
docker build --target full -t blkhole:full .
```

All four targets set:

- `BLKHOLE_DATA_DIR=/data`
- `BLKHOLE_SOCKET=/tmp/blkhole.sock` (kept inside the container filesystem to avoid Unix-socket issues on macOS/Windows/NFS bind mounts)
- `/blkhole` directly executable via `docker exec`

---

## Deployment Patterns

### Option 1: Single Bind-Mount (Simplest)

Mount one host directory to `/data`. On first start, blkhole auto-seeds `./blkhole/config.yml` which you can edit directly on the host — changes reload automatically via `fsnotify`.

```yaml
# docker-compose.yml
services:
  blkhole:
    build:
      context: .
      target: duckdb # minimal | duckdb | unbound | full
    container_name: blkhole
    restart: unless-stopped
    environment:
      BLKHOLE_DOMAIN: blkhole.example.com
    ports:
      - "80:80"
      - "443:443"
      - "853:853/tcp"
      - "853:853/udp"
    volumes:
      - ./blkhole:/data
```

### Option 2: GitOps Read-Only Config Split

Keep `config.yml` and local lists version-controlled and mounted read-only while runtime state (`users/`, `logs/`, `certs/`, `ca/`, `session.key`) lives in a named volume:

```yaml
# docker-compose.yml
services:
  blkhole:
    build:
      context: .
      target: full
    container_name: blkhole
    restart: unless-stopped
    environment:
      BLKHOLE_CONFIG: /etc/blkhole/config.yml
    ports:
      - "80:80"
      - "443:443"
      - "853:853/tcp"
      - "853:853/udp"
    volumes:
      - ./config.yml:/etc/blkhole/config.yml:ro
      - ./lists:/etc/blkhole/lists:ro
      - blkhole-data:/data

volumes:
  blkhole-data:
```

> **Tip for GitOps mounts:** Docker single-file bind-mounts (`./config.yml:/etc/blkhole/config.yml:ro`) stay pinned to the original inode when an editor (like Helix or Vim) saves via atomic rename — neither `fsnotify` nor `config reload` / `SIGHUP` will see the replacement until the container is recreated. For seamless live reloads, mount the parent directory instead (e.g. `./config:/etc/blkhole:ro`).

### Option 3: Local Development (Plain HTTP)

```yaml
services:
  blkhole:
    build:
      context: .
      target: duckdb
    container_name: blkhole
    restart: unless-stopped
    environment:
      BLKHOLE_PORT: "8080"
    ports:
      - "127.0.0.1:8080:8080"
    volumes:
      - ./blkhole:/data
```

Note: Plain HTTP port mode (`BLKHOLE_PORT`) is for local development and testing only. Production deployments, Apple `.mobileconfig` profiles, DoT/DoQ (port 853), and the private Root CA HTTPS block page require standalone mode (`BLKHOLE_DOMAIN`).

---

## Admin Commands in Docker

All Admin CLI commands work identically across all four targets via `docker exec`:

```sh
# Check server health and counts
docker exec blkhole /blkhole status

# Validate or reload config.yml
docker exec blkhole /blkhole config validate
docker exec blkhole /blkhole config reload

# Create an open or named invite (with terminal QR code)
docker exec -it blkhole /blkhole u new --qr
docker exec -it blkhole /blkhole u new ari --qr

# List users and active invites
docker exec blkhole /blkhole u ls

# Reset credentials (keeps devices & DNS working) or full account
docker exec -it blkhole /blkhole u reset ari --auth --qr
docker exec -it blkhole /blkhole u reset ari --all --qr

# Permanently remove a user
docker exec blkhole /blkhole u rm ari
```

---

## Healthcheck

blkhole exposes a lightweight `GET /health` endpoint returning `200 OK` on the configured HTTP/HTTPS listener.
