# blkhole

Self-hosted, agent-first encrypted DNS blocker. One Pure-Go binary (`CGO_ENABLED=0`), plain YAML files, Passkey-only browser auth, Parquet query logs, and an embedded remote MCP server.

> **v0.2 clean break:** v0.2 replaces SQLite, passwords/TOTP, and the legacy web dashboard with YAML files, Passkeys, Parquet logs, and MCP. There is no automated migration from v0.1.

## Features

- **Encrypted DNS core:** DNS-over-HTTPS (`/dns-query`), DNS-over-TLS, and DNS-over-QUIC (port 853 TCP/UDP) with per-device `{hash}.{domain}` endpoints, lock-free atomic snapshot evaluation, and automatic Let's Encrypt TLS.
- **HTTPS block page:** Persistent private Root CA (`/api/ca.cer`, bundled in Apple `.mobileconfig` profiles) serving `/blocked` for top-level navigations and `204` for blocked subresources without logging foreign URLs.
- **YAML-backed config with live reload:** Admin-owned `config.yml` (auto-seeded with curated blocklists on first start) + per-user `users/<name>.yml` and `users/<name>.auth.yml`, watched automatically via `fsnotify` or reloaded via `blkhole config reload` / `SIGHUP`.
- **Passkey-only web auth:** WebAuthn Level 3 (Touch ID, Face ID, iCloud Keychain, Windows Hello, Android biometrics, security keys) with signed `HttpOnly` sessions. Irreversible and security actions live strictly in the minimal web setup UI — never in MCP.
- **Embedded remote MCP server (`/mcp`):** Stateless Streamable HTTP with 13 surgical, non-destructive tools and a guided `/onboarding` prompt for Claude Code, Codex, Cursor, or any MCP client.
- **Parquet logs + sandboxed DuckDB SQL:** Non-blocking per-user Parquet batches with daily compaction, configurable retention, Pure-Go `get_logs`/`get_stats`, Parquet export (`/api/logs/export`), and ad-hoc read-only SQL via a short-lived sandboxed `duckdb` CLI subprocess.

## Quick Start

### Docker (default `duckdb` target)

```sh
docker build -t blkhole .
docker run -d --name blkhole \
  -v ./blkhole:/data \
  -p 80:80 -p 443:443 -p 853:853 -p 853:853/udp \
  -e BLKHOLE_DOMAIN=blkhole.example.com \
  blkhole
```

Create your first invite link (prints URL + terminal QR code):

```sh
docker exec -it blkhole /blkhole u new ari --qr
```

Open the invite link in your browser, register a Passkey, copy the MCP snippet into your AI agent, and run `/onboarding`.

See [docs/docker.md](docs/docker.md) for all four Docker targets (`minimal`, `duckdb`, `unbound`, `full`), read-only GitOps config mounts, and Compose examples.

### Bare Metal (`go install` / from source)

Requires Go 1.26+ (no C compiler needed):

```sh
CGO_ENABLED=0 go install github.com/blkhole-sh/blkhole@latest
```

When building from a local checkout, run `just build` so the frontend assets in `static/` are freshly compiled before `go build` embeds them. (Published releases on `main` ship with prebuilt `static/` assets automatically.)

Run in standalone HTTPS/DoT/DoQ mode:

```sh
blkhole serve -d blkhole.example.com
```

Or local plain HTTP mode (local development and testing only):

```sh
blkhole serve -p 8080
```

Then issue an invite from another terminal:

```sh
blkhole u new ari --qr
```

## Documentation

- [Configuration Reference](docs/config.md) — `config.yml`, `users/<name>.yml`, `users/<name>.auth.yml`, list formats, live inheritance, `when` syntax, and validation rules
- [Admin CLI Reference](docs/cli.md) — `serve`, `status`, `config validate|reload`, `user|u new|list|remove|reset`, and Unix-socket / offline `flock` behavior
- [MCP & Analytics Guide](docs/mcp.md) — connecting agents to `/mcp`, all 13 tools, `/onboarding`, and DuckDB `logs` SQL examples
- [Docker Deployment Guide](docs/docker.md) — `minimal`, `duckdb`, `unbound`, and `full` targets, bind-mount vs. GitOps mounts, and Compose setups

## Development

```sh
just dev     # SolidJS dev server (bun) + Go backend with hot reload (air)
just build   # production web assets + Pure-Go binary (CGO_ENABLED=0)
just test    # Go + frontend unit tests
```

Frontend browser tests (inside `web/`):

```sh
bun run build
bunx playwright install chromium # once
bunx playwright test
```

## License

AGPL-3.0
