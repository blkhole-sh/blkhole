# blkhole

Self-hosted encrypted DNS blocker with YAML config, Passkey login, Parquet query logs, and an embedded MCP server. Ships as a single Pure-Go binary with no C dependencies.

v0.2 replaces SQLite, passwords/TOTP, and the legacy dashboard with YAML files, Passkeys, Parquet logs, and MCP. There is no automated migration from v0.1.

## Overview

- DNS-over-HTTPS, DNS-over-TLS, and DNS-over-QUIC (port 853 TCP/UDP) with per-device endpoints and automatic Let's Encrypt certificates.
- Private Root CA (bundled in Apple `.mobileconfig` profiles) that serves a local `/blocked` page for top-level navigations and HTTP 204 for blocked subresources without logging foreign URLs.
- Plain YAML config (`config.yml` and `users/<name>.yml`) with automatic live reload on file changes or SIGHUP.
- Passkey-only web login (WebAuthn Level 3) for setup and security actions.
- Stateless Streamable HTTP MCP server at `/mcp` with 13 non-destructive tools and an `/onboarding` prompt for any compatible MCP client.
- Per-user Parquet query logs with daily compaction, built-in log/stats queries, Parquet export, and optional read-only SQL via a sandboxed DuckDB CLI.

## Quick Start

### Docker

The default image target includes DuckDB for SQL queries over logs.

```sh
docker build -t blkhole .
docker run -d --name blkhole \
  -v ./blkhole:/data \
  -p 80:80 -p 443:443 -p 853:853 -p 853:853/udp \
  -e BLKHOLE_DOMAIN=blkhole.example.com \
  blkhole
```

Create an invite link (prints URL and a terminal QR code):

```sh
docker exec -it blkhole /blkhole u new ari --qr
```

Open the invite link in a browser, register a Passkey, connect your MCP client to `/mcp`, and run `/onboarding`.

See [docs/docker.md](docs/docker.md) for all four image targets (`minimal`, `duckdb`, `unbound`, `full`), read-only GitOps mounts, and Compose examples.

### Bare Metal

Requires Go 1.26+.

```sh
go install github.com/blkhole-sh/blkhole@latest
```

Published builds on main include prebuilt web assets. When building from a local checkout, run `just build` so the frontend assets in `static/` are compiled before embedding.

Start in standalone HTTPS/DoT/DoQ mode (or `-p 8080` for local HTTP development):

```sh
blkhole serve -d blkhole.example.com
```

To bind ports 80, 443, and 853 without root, allow privileged port binding via `setcap 'cap_net_bind_service=+ep' "$(which blkhole)"` (or systemd `AmbientCapabilities=CAP_NET_BIND_SERVICE`) on Linux, or `mac_portacl` on FreeBSD.

Create an invite from another terminal:

```sh
blkhole u new ari --qr
```

## Documentation

- [Configuration](docs/config.md) — config files, blocklist formats, inheritance, schedules, and validation
- [Admin CLI](docs/cli.md) — server flags, config reload, user invites, and account resets
- [MCP & Analytics](docs/mcp.md) — connecting any MCP client, tool reference, and DuckDB SQL queries
- [Docker](docs/docker.md) — image targets, Compose setups, and GitOps mounts

## Development

```sh
just dev     # frontend dev server + Go backend with hot reload
just build   # production frontend assets + Go binary
just test    # Go and frontend unit tests
```

Browser tests (inside `web/`):

```sh
bun run build
bunx playwright install chromium # once
bunx playwright test
```

## License

AGPL-3.0
