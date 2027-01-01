# Configuration

All state lives in plain YAML and Parquet files under the data directory (default `~/.config/blkhole`, or `/data` in Docker).

```text
<data-dir>/
├── config/
│   ├── config.yml                  # Server settings, shared lists, default baseline
│   ├── lists/                      # Optional local blocklist files
│   └── users/
│       └── ari/
│           ├── config.yml          # User devices, lists, baseline, schedules
│           ├── auth.yml            # Passkeys, MCP token hash, device hashes (0600)
│           └── lists/              # Per-user list directory
├── logs/
│   └── ari/
│       ├── 2026-12-20.parquet          # Compacted daily file
│       └── 2026-12-21/
│           └── 1734740100123456.parquet # Live batch files
├── tls/
│   ├── acme/                       # Let's Encrypt cache (regenerable)
│   └── ca/                         # Private Root CA (backup-critical)
├── session.key                     # Auto-generated HMAC key (0600)
├── blkhole.lock                    # Exclusive server lock
└── admin.sock                      # Admin IPC Unix socket (0600)
```

## `config/config.yml`

Admin-owned server configuration. If missing on first start in a writable directory, blkhole writes a starter file with five StevenBlack lists (`ads`, `social`, `gambling`, `fakenews`, `porn`) and `baseline: [ads]`.

The server treats `config.yml` as read-only and reloads changes automatically via file watching, `blkhole config reload`, or SIGHUP. Check edits offline with `blkhole config validate`.

```yaml
settings:
  domain: blkhole.example.com
  # port: 8080
  upstream: 9.9.9.9:53
  # block_ipv4:
  # block_ipv6:
  log_retention_days: 90
  list_refresh: 6h
  invite_ttl: 24h

lists:
  ads: https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts
  local-ads: ./lists/custom.hosts

  social:
    source: https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/social/hosts
    allow:
      - linkedin.com

  streaming:
    block:
      - netflix.com
      - twitch.tv

baseline: [ads, local-ads]
```

### Settings

Precedence: CLI flags > `BLKHOLE_*` env vars > `config.yml` > defaults.

| Field | Env var | Default | Notes |
|---|---|---|---|
| `domain` | `BLKHOLE_DOMAIN` | none | Standalone HTTPS, DoH, DoT/DoQ on 853, private Root CA. Exclusive with `port`. |
| `port` | `BLKHOLE_PORT` | none | Plain HTTP mode for local development only. Exclusive with `domain`. |
| `upstream` | `BLKHOLE_UPSTREAM` | 9.9.9.9:53 | Upstream DNS (`ip:port`). Legacy `BLKHOLE_UPSTREAM_DNS` also works. |
| `block_ipv4` | `BLKHOLE_BLOCK_IPV4` | auto | IPv4 for blocked A queries (auto-resolved from domain in standalone mode). |
| `block_ipv6` | `BLKHOLE_BLOCK_IPV6` | auto | IPv6 for blocked AAAA queries (auto-resolved from domain in standalone mode). |
| `log_retention_days` | `BLKHOLE_LOG_RETENTION_DAYS` | 90 | Parquet log retention in days (0 = unlimited). |
| `list_refresh` | `BLKHOLE_LIST_REFRESH` | 6h | Refresh interval for remote blocklists. |
| `invite_ttl` | `BLKHOLE_INVITE_TTL` | 24h | Default lifetime for invite and recovery links. |

Runtime paths and secret (env / CLI flag only):

| Env var | Flag | Default | Notes |
|---|---|---|---|
| `BLKHOLE_DATA_DIR` | `--data-dir` | `~/.config/blkhole` | Root data directory (`/data` in Docker). |
| `BLKHOLE_CONFIG` | `--config` | `<data-dir>/config/config.yml` | Explicit `config.yml` path (for read-only GitOps mounts). |
| `BLKHOLE_SOCKET` | `--socket` | `<data-dir>/admin.sock` | Admin IPC socket (`/tmp/blkhole.sock` in Docker). |
| `BLKHOLE_SECRET` | — | auto (`session.key`) | Optional hex-encoded 32–64 byte session signing key. |

### Lists

Shared lists are compiled once in memory and inherited live by all users. Each entry is either a shorthand source string or an object with `source`, `block`, and/or `allow` (at least one required). List names must match `^[a-z0-9][a-z0-9-]{0,62}$`.

Supported source formats:

- Plain domain lists (one domain per line; `#` and `!` comments ignored)
- Hosts files (`0.0.0.0`, `127.0.0.1`, `::`, `::1`)
- Adblock / AdGuard DNS rules (`||example.com^` and `@@||example.com^`; cosmetic/path rules skipped)
- Wildcard domains (leading `*.` stripped; subdomains always match)
- YAML files (`.yml` / `.yaml` with `block` and `allow` arrays, local admin paths only)

Local file paths in any supported format are allowed in `config/config.yml` (resolved relative to the directory containing `config.yml`). User configs accept HTTPS URLs (with SSRF checks blocking private/loopback/reserved IPs), inline rules, and user-scoped YAML list files (`./lists/<list-name>.yml`, confined inside `config/users/<name>/lists/`).

### Baseline

List names active 24/7 for every user who does not override `baseline`. Schedules belong in user configs, not `config.yml`.

## `config/users/<name>/config.yml`

Per-user settings, devices, lists, baseline override, and schedules. Usually edited via MCP (except `settings.logging`, which is web-only); manual edits reload automatically.

```yaml
settings:
  timezone: Europe/Berlin
  logging: true

devices:
  macbook: macos
  iphone: ios

lists:
  deep-work:
    block:
      - youtube.com
      - reddit.com
    allow:
      - music.youtube.com

baseline: [ads, local-ads]

schedules:
  work:
    devices: [macbook, iphone]
    lists: [social, deep-work]
    when:
      weekdays: 09:00-17:00

  sleep:
    devices: all
    lists: [social, streaming]
    when:
      daily: 22:00-07:00
```

- **settings**: `timezone` (IANA name, default UTC) and `logging` (bool, default true, web-only).
- **devices**: `<name>: <os>`. Names must match `^[a-z0-9][a-z0-9-]{0,31}$` and cannot be `all`. Allowed OS values: `macos`, `ios`, `android`, `linux`, `windows`, `other`.
- **lists**: Supports inline `block`/`allow` rules, remote HTTPS URLs, and per-user YAML domain list files (`./lists/<list-name>.yml` stored inside `config/users/<name>/lists/` in `{ block, allow }` YAML format; manual edits reload automatically). A user list with the same name overrides the global list for that user.
- **baseline**: Omit to inherit `config.yml`, set `[]` to disable, or list explicit names to replace.
- **schedules**: `devices` (`"all"` or device list), `lists` (one or more list names), `when` (day-to-time map in user's timezone), and optional `enabled` (default true).

### Schedule `when` Syntax

- Day keys: comma-separated `mon`..`sun`, or `weekdays`, `weekend`, `daily`.
- Time values: `HH:MM-HH:MM` (24-hour, start != end), `24h`, or comma-separated windows (e.g. `09:00-12:00, 13:30-17:00`). When end < start (e.g. `22:00-07:00`), the window spans overnight into the next day.

## `config/users/<name>/auth.yml`

Server-managed credentials file (mode 0600, never exposed over MCP). Stores `auth_revision`, per-device DNS hashes (`devices`), the SHA-256 `mcp_token` hash, and WebAuthn `user_id` + `passkeys`.

## Evaluation Order and Validation

1. Unknown device hash returns REFUSED.
2. Active lists for the device are collected from effective `baseline` plus all enabled schedules matching the device and current time in `settings.timezone`.
3. Queried domains are normalized (lowercased, trailing dot and leading `www.` stripped).
4. Subdomains match parent rules; more specific domains win (`music.youtube.com` overrides `youtube.com`), and on an exact tie `allow` beats `block`.

Validation runs offline via `blkhole config validate`, on reload, and on every mutation. Unknown YAML keys, duplicate keys, multi-document YAML (`---`), dangling list/device references, invalid domains or timezones, and usernames outside `^[a-z0-9][a-z0-9_-]{1,31}$` (or colliding with reserved routes like `api`, `mcp`, `i`, `d`, `blocked`, `setup`, `admin`, `dns-query`, `health`) are rejected.
