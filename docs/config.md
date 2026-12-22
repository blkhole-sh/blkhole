# Configuration Reference

blkhole stores all state as plain YAML and Parquet files inside its data directory (default `~/.config/blkhole`, or `/data` in Docker).

```text
<data-dir>/
├── config.yml                  # Server settings and shared lists/baseline (admin-managed)
├── lists/                      # Optional local blocklist files referenced by config.yml
├── users/
│   ├── ari.yml                 # User configuration (managed via MCP)
│   └── ari.auth.yml            # Passkeys, MCP token hash, device hashes (0600, server-managed)
├── logs/
│   └── ari/
│       ├── 2026-12-20.parquet          # Compacted daily Parquet file
│       └── 2026-12-21/
│           └── 1734740100123456.parquet # Live batch Parquet files
├── certs/                      # Let's Encrypt autocert cache
├── ca/                         # Private Root CA key and certificate
├── session.key                 # Auto-generated HMAC session signing key (0600)
├── blkhole.lock                # Exclusive flock held by running server
└── admin.sock                  # Local Unix socket for Admin CLI IPC (0600)
```

---

## `config.yml`

Admin-owned instance configuration. On first startup, if `config.yml` does not exist yet and the directory is writable, blkhole writes a curated starter `config.yml` containing the five StevenBlack lists (`ads`, `social`, `gambling`, `fakenews`, `porn`) with `baseline: [ads]`.

The running server treats `config.yml` as read-only and reloads it (along with any referenced local list files) automatically via `fsnotify`, or manually via `blkhole config reload` / `SIGHUP`. Validate edits offline with `blkhole config validate`.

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
  gambling: https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/gambling/hosts
  custom: ./lists/custom.hosts

  social:
    source: https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/social/hosts
    allow:
      - linkedin.com

  streaming:
    block:
      - netflix.com
      - twitch.tv

baseline: [ads, gambling]
```

### `settings`

Precedence order: **CLI flags > `BLKHOLE_*` environment variables > `config.yml` > defaults**.

| Field | Env var | Type | Default | Description |
|---|---|---|---|---|
| `domain` | `BLKHOLE_DOMAIN` | string | none | Standalone mode: HTTPS (Let's Encrypt), DoH, DoT/DoQ on 853, private Root CA. Mutually exclusive with `port`. |
| `port` | `BLKHOLE_PORT` | int | none | Plain HTTP mode for local development and testing only (`localhost`). Mutually exclusive with `domain`. |
| `upstream` | `BLKHOLE_UPSTREAM` | string | `9.9.9.9:53` | Upstream DNS resolver (`ip:port`). Legacy `BLKHOLE_UPSTREAM_DNS` is also accepted. |
| `block_ipv4` | `BLKHOLE_BLOCK_IPV4` | string | auto | IPv4 returned for blocked `A` queries. Auto-resolved from `domain` when omitted in standalone mode. |
| `block_ipv6` | `BLKHOLE_BLOCK_IPV6` | string | auto | IPv6 returned for blocked `AAAA` queries. Auto-resolved from `domain` when omitted in standalone mode. |
| `log_retention_days` | `BLKHOLE_LOG_RETENTION_DAYS` | int | `90` | Days to retain Parquet query logs per user (`0` = unlimited). |
| `list_refresh` | `BLKHOLE_LIST_REFRESH` | duration | `6h` | Refresh interval for remote blocklist URLs. |
| `invite_ttl` | `BLKHOLE_INVITE_TTL` | duration | `24h` | Default lifetime for RAM-only invite and recovery links. |

Additional runtime paths (env / CLI flag only):

| Env var | Flag | Default | Description |
|---|---|---|---|
| `BLKHOLE_DATA_DIR` | `--data-dir` | `~/.config/blkhole` (`/data` in Docker) | Root directory for users, logs, certs, and runtime state. |
| `BLKHOLE_CONFIG` | `--config` | `<data-dir>/config.yml` | Explicit path to `config.yml` (useful for read-only Docker GitOps mounts). |
| `BLKHOLE_SOCKET` | `--socket` | `<data-dir>/admin.sock` (`/tmp/blkhole.sock` in Docker) | Unix domain socket path for Admin CLI IPC. |
| `BLKHOLE_SECRET` | — | auto-generated (`session.key`) | Optional hex-encoded 32–64 byte session signing key. |

### `lists`

Shared blocklists inherited live by all users. Remote lists declared in `config.yml` are fetched and compiled once in memory and shared by pointer across users.

Each list accepts either a **shorthand string** or an **object**:

```yaml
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
```

| Field | Type | Description |
|---|---|---|
| `source` | string | Remote `https://` URL or local file path (relative paths resolve against the directory containing `config.yml`). |
| `block` | string[] | Inline domains to block. |
| `allow` | string[] | Inline domains to allow (exceptions). |

At least one of `source`, `block`, or `allow` must be present. List names must match `^[a-z0-9][a-z0-9_-]{0,63}$`.

#### Supported List Formats

1. **Plain domain lists** — one domain per line (`ads.example.com`); blank lines and `#` / `!` comments ignored.
2. **Hosts files** — `0.0.0.0`, `127.0.0.1`, `::`, or `::1` followed by one or more domains and optional `#` comment.
3. **Adblock / AdGuard DNS syntax** — `||example.com^` (block) and `@@||example.com^` (allow). Browser cosmetic/path rules are skipped.
4. **Wildcard lists** — leading `*.` normalized to `example.com` (subdomains match automatically).
5. **YAML list files** (`.yml` / `.yaml`, local admin paths only):
   ```yaml
   block:
     - tracker.example.com
   allow:
     - safe.example.com
   ```

> **Security boundary:** Local file paths in `lists` are allowed **only** in `config.yml`. User configs (`users/<name>.yml`) only accept `https://` URLs (with SSRF protection blocking private/loopback/reserved IPs) and inline `block`/`allow` rules.

### `baseline`

Flat list of list names active 24/7 by default for all users who do not override `baseline` in their own config. Schedules are per-user and are not allowed in `config.yml`.

---

## `users/<name>.yml`

Per-user rules, devices, schedules, timezone, and logging flag. Managed in day-to-day use via MCP (except `settings.logging`, which is controlled exclusively in the web setup UI). External admin edits are validated and reloaded automatically via `fsnotify`.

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

baseline: [ads, gambling]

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

### `settings`

| Field | Type | Default | Description |
|---|---|---|---|
| `timezone` | string | `UTC` | IANA timezone name (e.g. `Europe/Berlin`, `America/New_York`) for schedule windows and `get_stats` buckets. |
| `logging` | bool | `true` | Enables or disables Parquet query logging for this user. Managed only from the web setup UI. |

### `devices`

Map of `<device-name>: <os>`.

- Device names must match `^[a-z0-9][a-z0-9._-]{0,63}$` and cannot be `all`.
- Allowed OS values: `macos`, `ios`, `android`, `linux`, `windows`, `other`.
- Per-device DNS hashes live in `users/<name>.auth.yml`.

### `lists`

Same syntax as `config.yml`, without local file paths. User lists inherit all lists from `config.yml`; defining the same name overrides the admin list for this user.

### `baseline`

- **Omitted:** Live-inherits `baseline` from `config.yml`.
- **Empty (`[]`):** Disables baseline blocking completely.
- **Non-empty (`[ads]`):** Replaces the inherited baseline for this user.

### `schedules`

| Field | Type | Required | Description |
|---|---|---|---|
| `enabled` | bool | no (default `true`) | Set `false` to pause a schedule without deleting it. |
| `devices` | string[] or `"all"` | yes | Device names from `devices`, or `"all"` to target every device of the user. |
| `lists` | string[] | yes | One or more list names (user-defined or inherited from `config.yml`). |
| `when` | map | yes | Map of day specs to time ranges in `settings.timezone`. |

#### `when` Syntax

- **Day keys:** Comma-separated weekdays (`mon`, `tue`, `wed`, `thu`, `fri`, `sat`, `sun`) or aliases (`weekdays`, `weekend`, `daily`).
- **Time values:**
  - `HH:MM-HH:MM` (24-hour format, start != end).
  - Overnight spans when end < start (e.g. `22:00-07:00` runs from 22:00 on the listed day until 07:00 the next morning).
  - `24h` for the full day.
  - Multiple comma-separated windows (e.g. `09:00-12:00, 13:30-17:00`).

---

## `users/<name>.auth.yml`

Server-managed credentials file (`0600`, prefixed with `# Managed by blkhole — do not edit manually`). Never exposed over MCP.

```yaml
# Managed by blkhole — do not edit manually
auth_revision: 1
devices:
  macbook: "a8f3c91d"
  iphone: "9e4b21c0"

mcp_token: sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855

webauthn:
  user_id: "9f8c2a1e7b4d0f3a6e5c8b2d1a4f7e90"
  passkeys:
    - id: ARg7kP9mQ2xL8vN4wT1yZ6bC3dF5hJ0kM2nP8qR4sV6w
      name: MacBook Touch ID
      public_key: pQECAyYgASFY...
      sign_count: 14
      backup_eligible: true
      backup_state: true
      transports: [internal, hybrid]
```

---

## Filter Precedence & Strict Validation

### DNS Evaluation Order

1. Unknown `deviceHash` → `REFUSED`.
2. Collect active lists for that device: effective `baseline` + all enabled `schedules` matching the device and current wall-clock time in `settings.timezone`.
3. Normalize domain (lowercase, strip trailing `.` and leading `www.`).
4. Evaluate rules across all active lists:
   - Subdomains match parent rules (`ads.youtube.com` matches `youtube.com`).
   - **More specific domain wins** (`music.youtube.com` overrides `youtube.com`).
   - On an exact domain tie, **`allow` wins over `block`**.

### Strict Validation

Enforced by `blkhole config validate`, on reload, and on every mutation:

- Unknown YAML keys, duplicate keys, and multi-document (`---`) YAML are rejected.
- Every list referenced in `baseline` or `schedules` must exist in the effective list set.
- Every device referenced in `schedules` must exist in `devices` (or be `"all"`).
- All domains must pass RFC label validation after normalization.
- `settings.timezone` must be a valid IANA timezone.
- Usernames must match `^[a-z0-9][a-z0-9_-]{1,31}$` and cannot collide with reserved routes (`i`, `d`, `mcp`, `api`, `blocked`, `setup`, `admin`, `assets`, `static`, `dns-query`, `health`, `favicon.ico`, `robots.txt`).
