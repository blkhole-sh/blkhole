# blkhole

Self-hosted encrypted DNS that blocks ads, trackers, and distractions.

One Go binary. SQLite for storage, Let's Encrypt for certificates, and a web UI
for everything else.

![Dashboard with query volume, block rate, active schedules, and connected devices](docs/dashboard.png)

## Features

- DNS-over-HTTPS, DNS-over-TLS, and DNS-over-QUIC with per-device endpoints
- Blocklists (URL import, manual rules, five default lists on signup) and 5-minute schedules
- HTTPS block page via a persistent private Root CA, distributed through `/api/ca.cer`, Apple `.mobileconfig`, and the device setup UI
- Dashboard stats, 90-day query log with CSV export, and TOTP two-factor authentication
- Automatic HTTPS via Let's Encrypt, including device subdomains

## How it works

Each device gets a random hash and its own endpoint at
`{deviceHash}.yourdomain.com` (`/dns-query` for DoH, port `853` for DoT/DoQ).
Active schedules and blocklists determine what gets blocked; more specific rules
and exceptions win. Unknown device hashes are refused.

In standalone mode (`-d`), blocked queries resolve to the instance (auto-detected
from `-d`'s A/AAAA records or set via `--block-ipv4`/`--block-ipv6`). Top-level
browser navigations redirect to `https://<domain>/blocked` using a private Root
CA stored in the config directory; subresources get `204 No Content` without
logging third-party paths. Install the Root CA from the device setup modal
(bundled in the Apple `.mobileconfig` or downloadable at `/api/ca.cer`) to avoid
browser warnings. Without block IPs, blocked queries return `NXDOMAIN`.

## Installation

### `go install`

Requires Go 1.26+ and a C compiler (`gcc` or `clang`) for SQLite:

```sh
CGO_ENABLED=1 go install github.com/blkhole-sh/blkhole@latest
```

### Docker

```sh
docker build -t blkhole .
docker run -d \
  -v blkhole-data:/root/.config/blkhole \
  -p 80:80 -p 443:443 -p 853:853 -p 853:853/udp \
  blkhole -d yourdomain.com -s $(openssl rand -hex 32)
```

For a self-contained recursive resolver with Unbound (`Client -> blkhole:53 -> Unbound:5353`),
build with `Dockerfile.unbound`.

## Running

### Standalone (recommended)

Terminates TLS with Let's Encrypt and runs DoH, DoT, DoQ, and the private Root CA:

```sh
blkhole -d yourdomain.com -s $(openssl rand -hex 32)
```

Ports 80, 443, and 853 (TCP/UDP) must be reachable, and DNS for `yourdomain.com`
and `*.yourdomain.com` must point to the server.

### Plain HTTP (local testing or reverse proxy)

```sh
blkhole -p 8080 -s $(openssl rand -hex 32)
```

The web UI and DoH work behind a TLS proxy such as Caddy
(`yourdomain.com, *.yourdomain.com { reverse_proxy localhost:8080 }`). DoT, DoQ,
and private Root CA block pages only run in standalone mode.

### Flags

| Flag | Env var | Description | Default |
|---|---|---|---|
| `-d <domain>` | `BLKHOLE_DOMAIN` | Standalone mode: HTTPS (autocert), DoT/DoQ on 853, private Root CA | none |
| `-p <port>` | `BLKHOLE_PORT` | Plain HTTP mode | none |
| `-u <host:port>` | `BLKHOLE_UPSTREAM_DNS` | Upstream DNS server | `9.9.9.9:53` |
| `-s <hex>` | `BLKHOLE_SECRET` | Session and 2FA secret (hex-encoded, 32-64 bytes) | required |
| `--block-ipv4 <ip>` | `BLKHOLE_BLOCK_IPV4` | IPv4 returned for blocked A queries (auto-resolved from `-d` if omitted) | auto / none |
| `--block-ipv6 <ip>` | `BLKHOLE_BLOCK_IPV6` | IPv6 returned for blocked AAAA queries (auto-resolved from `-d` if omitted) | auto / none |

`-d` and `-p` are mutually exclusive; one is required.

## First steps & operations

1. Open the web UI and create an account. The first account (database ID `1`) is
   the instance administrator and controls the upstream DNS setting.
2. Add a device under **Devices** and follow its setup modal (on Apple devices,
   install the `.mobileconfig` and enable full trust for the Root CA).
3. Add blocklists and schedules as needed.

- **Two-factor authentication:** Enable TOTP in Settings and save the eight
  recovery codes separately. Keep `BLKHOLE_SECRET` stable and backed up, and
  keep the server clock synced.
- **Upgrades:** Back up your SQLite database before upgrading.

## Development

```sh
just dev     # frontend dev server (bun) + backend with hot reload (air)
just build   # production build: web assets + Go binary
go test ./...
```

The frontend in `web/` uses SolidJS 2, UnoCSS, Biome, and Bun 1.5+. For
browser tests, run `bun run build`, `bunx playwright install chromium` (once),
and `bunx playwright test` inside `web/`.

## License

AGPL-3.0
