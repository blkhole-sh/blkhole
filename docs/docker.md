# Docker

The multi-stage `Dockerfile` builds a static Go binary (`CGO_ENABLED=0`) and offers four targets depending on whether you want local recursive DNS (Unbound) and/or SQL log queries (DuckDB).

## Targets

| Target | Base image | Includes | Use when |
|---|---|---|---|
| `duckdb` (default) | distroless/cc-debian13 | blkhole + pinned DuckDB CLI | Standard setup with MCP SQL analytics and no shell |
| `minimal` | distroless/static-debian13 | blkhole only | Smallest image (`get_logs` / `get_stats` work; `query_logs` disabled) |
| `unbound` | debian:bookworm-slim | blkhole + tini + Unbound | Local recursive DNS without third-party upstream |
| `full` | debian:bookworm-slim | blkhole + tini + Unbound + DuckDB | Local recursive DNS and SQL analytics |

Build a target (`docker build .` builds `duckdb`):

```sh
docker build -t blkhole:duckdb .
docker build --target minimal -t blkhole:minimal .
docker build --target unbound -t blkhole:unbound .
docker build --target full -t blkhole:full .
```

Every target sets `BLKHOLE_DATA_DIR=/data`, puts the admin socket at `BLKHOLE_SOCKET=/tmp/blkhole.sock` (inside the container so bind mounts do not break Unix sockets), and installs `/blkhole` for `docker exec`.

## Compose Examples

### Single Bind-Mount

Mount one host directory to `/data`. On first start blkhole creates `./blkhole/config/config.yml`; edits on the host reload automatically.

```yaml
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

### Read-Only GitOps Config Split

Keep `config.yml` and local lists read-only in a mounted directory while runtime state (`config/users/`, `logs/`, `tls/acme/`, `tls/ca/`, `session.key`) lives in a named volume:

```yaml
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
      - ./config:/etc/blkhole:ro
      - blkhole-data:/data

volumes:
  blkhole-data:
```

Mount the parent directory (`./config:/etc/blkhole:ro`) rather than a single file. Single-file Docker bind-mounts stay pinned to the old inode when editors save via atomic rename, so neither file watching nor reload signals see the updated file until the container is recreated.

### Local HTTP Development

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

Plain HTTP mode (`BLKHOLE_PORT`) is for local development only. Production TLS, DoT/DoQ, Apple `.mobileconfig` profiles, and the HTTPS block page require `BLKHOLE_DOMAIN`.

## Admin CLI and Healthcheck

All commands from [docs/cli.md](cli.md) work via `docker exec`:

```sh
docker exec blkhole /blkhole status
docker exec -it blkhole /blkhole u new ari --qr
docker exec blkhole /blkhole config reload
```

Healthcheck endpoint: `GET /health` returns HTTP 200 on the configured HTTP/HTTPS listener.
