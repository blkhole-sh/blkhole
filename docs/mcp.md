# MCP & Analytics Guide

blkhole embeds a zero-install **Streamable HTTP** MCP server directly at `https://<domain>/mcp` (Stateless mode, so server restarts never drop connected agents).

Authentication uses a per-user Bearer token (`Authorization: Bearer <token>`), compared in constant time against the SHA-256 hash stored in `users/<name>.auth.yml`. Every tool scopes strictly to the authenticated user.

---

## Connecting Your Agent

After completing the invite flow at `/i/<hash>` (or regenerating your token on `/`), configure your MCP client with the URL and Bearer token shown once in the UI.

### Claude Code

```sh
claude mcp add --transport http blkhole https://blkhole.example.com/mcp \
  --header "Authorization: Bearer <YOUR_MCP_TOKEN>"
```

### Codex (`~/.codex/config.toml`)

```toml
[mcp_servers.blkhole]
url = "https://blkhole.example.com/mcp"
http_headers = { Authorization = "Bearer <YOUR_MCP_TOKEN>" }
```

### Cursor (`.cursor/mcp.json`)

```json
{
  "mcpServers": {
    "blkhole": {
      "url": "https://blkhole.example.com/mcp",
      "headers": {
        "Authorization": "Bearer <YOUR_MCP_TOKEN>"
      }
    }
  }
}
```

### Generic Streamable HTTP JSON

```json
{
  "url": "https://blkhole.example.com/mcp",
  "transport": "streamable-http",
  "headers": {
    "Authorization": "Bearer <YOUR_MCP_TOKEN>"
  }
}
```

---

## Guided Onboarding (`/onboarding`)

blkhole exposes an MCP prompt named `onboarding` (invoked as `/onboarding` in Claude Code, Codex, and Cursor). It guides your agent through five steps:

1. Calls `get_config` silently to inspect available admin blocklists, default baseline, timezone, and existing devices.
2. Sets your IANA timezone via `set_timezone` and confirms blocking goals.
3. Adds your devices via `add_device` and hands over endpoints, OS setup instructions, and (for macOS/iOS) 5-minute `.mobileconfig` download links + scannable PNG QR codes.
4. Reviews the inherited `baseline` and configures any custom lists (`set_list`), baseline overrides (`set_baseline`), or schedules (`set_schedule`).
5. Verifies live DNS queries are arriving via `get_logs` (and tests rules with `check_domain`).

---

## Tool Reference (13 Surgical, Non-Destructive Tools)

### Read & Diagnose

| Tool | Arguments | Description |
|---|---|---|
| `get_config` | *(none)* | Returns your `users/<name>.yml` config, inherited admin lists & baseline (without exposing host paths), and server capabilities (`domain`, `duckdb_available`, `log_retention_days`, `logs_export_url`). |
| `get_device_setup` | `name` | Returns DoH/DoT/DoQ endpoints, `/api/ca.cer`, OS instructions, and (for `macos`/`ios`) 5-minute `/d/<token>` and `/d/<token>/qr` links plus an `image/png` QR code. |
| `check_domain` | `domain`, `device?` | Evaluates `domain` live against the active DNS snapshot, returning blocked/allowed and the winning `source` (`baseline` or `schedule:<name>`), `list`, and `matched_domain`. |

### Mutate (All Reversible, Strictly Validated)

| Tool | Arguments | Description |
|---|---|---|
| `set_timezone` | `timezone` | Updates `settings.timezone` (IANA validated). |
| `add_device` | `name`, `os` | Registers a device (`macos`, `ios`, `android`, `linux`, `windows`, `other`), updates the DNS snapshot immediately, and returns full `get_device_setup` output. |
| `set_list` | `name`, `source?`, `block?`, `allow?` | Creates or replaces a custom user list (`https://` URLs with SSRF checks and/or inline domains; local file paths are rejected). |
| `delete_list` | `name` | Deletes a custom user list; rejects if still referenced by `baseline` or `schedules`. |
| `set_baseline` | `lists?`, `inherit?` | Sets user `baseline` (ordered list names, `[]` to disable baseline blocking, or `inherit: true` to resume live inheritance from `config.yml`). |
| `set_schedule` | `name`, `devices`, `lists`, `when`, `enabled?` | Creates or updates a schedule (`devices` accepts `"all"` or an array of device names). |
| `delete_schedule` | `name` | Deletes a named schedule. |

### Read-Only Logs & Analytics

| Tool | Arguments | Description |
|---|---|---|
| `get_logs` | `device?`, `domain?`, `blocked?`, `from?`, `to?`, `limit?` | Pure-Go filtered query over your Parquet logs, ordered newest-first (default 100, max 500). |
| `get_stats` | `group_by`, `device?`, `from?`, `to?`, `blocked_only?`, `limit?` | Pure-Go aggregation by `domain`, `device`, `hour`, or `day` (using your configured IANA timezone for `hour`/`day`). |
| `query_logs` | `sql` | Read-only `SELECT` / `WITH` SQL query executed in a short-lived, strictly sandboxed `duckdb` CLI subprocess (capped at 500 rows). |

### Human-Only Actions (Excluded from MCP)

Destructive and security-critical operations are **never** exposed over MCP and require a Passkey-authenticated browser session at `https://<domain>/`:

- Regenerating the MCP bearer token
- Adding or removing Passkeys (the last passkey cannot be removed)
- Removing devices
- Toggling `settings.logging` or deleting query logs
- Deleting your account (requires fresh Passkey assertion)

---

## DuckDB `query_logs` SQL Reference

When the `duckdb` CLI binary is available (bundled in the `duckdb` and `full` Docker targets), `query_logs` exposes a single read-only view scoped exclusively to your own Parquet logs:

```text
logs(
  ts      TIMESTAMP,  -- UTC timestamp converted via to_timestamp(ts)
  device  VARCHAR,    -- device name
  domain  VARCHAR,    -- queried domain
  blocked BOOLEAN     -- true if blocked, false if allowed
)
```

Every invocation runs in an isolated `:memory:` process with a **5-second timeout**, **128 MB RAM cap**, **2 threads**, **500-row cap**, **1 MiB stdout cap**, `allowed_directories` locked to your own `logs/<username>/` directory with `enable_external_access = false`, extensions disabled, and `lock_configuration = true`.

### Example Queries

Top 20 blocked domains in the last 7 days:

```sql
SELECT domain, count(*) AS hits
FROM logs
WHERE blocked AND ts >= now() - INTERVAL 7 DAY
GROUP BY domain
ORDER BY hits DESC
LIMIT 20
```

Block rate per device:

```sql
SELECT
  device,
  count(*) AS total,
  sum(CASE WHEN blocked THEN 1 ELSE 0 END) AS blocked_count,
  round(100.0 * sum(CASE WHEN blocked THEN 1 ELSE 0 END) / count(*), 1) AS block_pct
FROM logs
GROUP BY device
ORDER BY total DESC
```

Hourly activity over the last 24 hours:

```sql
SELECT
  date_trunc('hour', ts) AS hour_utc,
  count(*) AS total,
  count(*) FILTER (WHERE blocked) AS blocked
FROM logs
WHERE ts >= now() - INTERVAL 24 HOUR
GROUP BY 1
ORDER BY 1
```

### Raw Parquet Export

Download a merged ZSTD-compressed `.parquet` file of your logs via HTTP (using either your browser session cookie or MCP Bearer token):

```sh
curl -H "Authorization: Bearer <YOUR_MCP_TOKEN>" \
  "https://blkhole.example.com/api/logs/export?from=2026-12-01&to=2026-12-31" \
  -o blkhole-logs.parquet
```
