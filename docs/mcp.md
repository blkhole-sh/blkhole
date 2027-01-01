# MCP & Analytics

blkhole exposes a stateless Streamable HTTP MCP server at `https://<domain>/mcp`.

Requests authenticate with either:

- **OAuth 2.1 (PKCE `S256` + Dynamic Client Registration)** — enabled automatically in standalone HTTPS mode for native remote connectors in Claude (web/desktop/mobile) and ChatGPT (web/desktop/mobile).
- **Static Bearer token** (`Authorization: Bearer <token>`) — verified in constant time against the SHA-256 hash in `config/users/<name>/auth.yml`, supported in parallel across all modes for CLI and editor MCP clients.

Every tool is scoped to the authenticated user.

## Connecting an MCP Client

### Claude & ChatGPT (Native OAuth 2.1 Connectors)

In standalone HTTPS mode (`settings.domain` configured with a public domain), blkhole publishes OAuth discovery metadata and handles Dynamic Client Registration automatically:

- Protected resource metadata (RFC 9728): `/.well-known/oauth-protected-resource` and `/.well-known/oauth-protected-resource/mcp`
- Authorization server metadata (RFC 8414): `/.well-known/oauth-authorization-server`
- Dynamic client registration (RFC 7591): `POST /oauth/register`
- Authorization & consent: `/oauth/authorize`
- Token exchange & refresh rotation: `POST /oauth/token`

To connect in **Claude** (web, desktop, or mobile) or **ChatGPT** (web, desktop, or mobile):

1. Add a new custom/remote MCP connector with URL `https://blkhole.example.com/mcp`.
2. Leave static auth headers blank — the client discovers OAuth 2.1 automatically via the `401` `WWW-Authenticate` `resource_metadata` challenge.
3. When redirected to `https://blkhole.example.com/oauth/authorize`, enter your username and sign in with your Passkey (if not already signed in), then approve the `mcp` scope.
4. Access tokens expire after 1 hour; refresh tokens rotate on every use with a 30-day sliding TTL and survive server restarts.

You can inspect and revoke connected OAuth clients anytime from your Passkey-protected setup page at `https://blkhole.example.com/` (or revoke all credentials with `blkhole u reset <user> --auth`).

OAuth 2.1 is disabled in local HTTP mode (`-p` / `localhost`); use a static Bearer token in local mode.

### CLI & Editor Clients (Static Bearer Token)

After finishing the invite flow at `/i/<hash>` (or regenerating your token on `/`), configure any MCP client that supports Streamable HTTP and custom headers:

- URL: `https://blkhole.example.com/mcp`
- Transport: Streamable HTTP
- Header: `Authorization: Bearer <YOUR_MCP_TOKEN>`

Generic JSON config:

```json
{
  "url": "https://blkhole.example.com/mcp",
  "transport": "streamable-http",
  "headers": {
    "Authorization": "Bearer <YOUR_MCP_TOKEN>"
  }
}
```

## Onboarding Prompt

The server provides an `onboarding` prompt (typically invoked as `/onboarding`). It inspects available lists with `get_config`, sets your timezone, adds your devices (including Apple `.mobileconfig` download links and QR codes), configures baseline/schedules, and verifies incoming DNS traffic with `get_logs`.

## Tools

### Read and Diagnose

| Tool | Arguments | Purpose |
|---|---|---|
| `get_config` | — | Returns user config (including list `storage` mode and file-backed `block`/`allow` rules without exposing host paths), inherited global lists/baseline, and server capabilities. |
| `get_device_setup` | `name` | Returns DoH/DoT/DoQ endpoints, `/api/ca.cer`, OS setup steps, and 5-minute Apple profile/QR links. |
| `check_domain` | `domain`, `device?` | Tests a domain against the live DNS snapshot and reports the matching list and rule. |

### Configure

| Tool | Arguments | Purpose |
|---|---|---|
| `set_timezone` | `timezone` | Updates `settings.timezone` (IANA validated). |
| `add_device` | `name`, `os` | Adds a device (`macos`, `ios`, `android`, `linux`, `windows`, `other`) and returns setup details. |
| `set_list` | `name`, `storage?`, `source?`, `block?`, `allow?` | Creates or replaces a user list (`storage: "inline"` default for inline rules or HTTPS URLs with SSRF checks; `storage: "file"` for a per-user YAML list file under `config/users/<name>/lists/`). |
| `delete_list` | `name` | Deletes a user list (and its managed YAML list file if unreferenced); fails if still referenced by baseline or schedules. |
| `set_baseline` | `lists?`, `inherit?` | Sets baseline lists, disables baseline with `[]`, or restores global inheritance with `inherit: true`. |
| `set_schedule` | `name`, `devices`, `lists`, `when`, `enabled?` | Creates or updates a schedule (`devices` is `"all"` or a list of device names). |
| `delete_schedule` | `name` | Deletes a schedule. |

### Query Logs

| Tool | Arguments | Purpose |
|---|---|---|
| `get_logs` | `device?`, `domain?`, `blocked?`, `from?`, `to?`, `limit?` | Filtered Parquet log lookup, newest first (default 100, max 500). |
| `get_stats` | `group_by`, `device?`, `from?`, `to?`, `blocked_only?`, `limit?` | Aggregates counts by `domain`, `device`, `hour`, or `day` in the user's timezone. |
| `query_logs` | `sql` | Read-only `SELECT` / `WITH` SQL query via a sandboxed DuckDB subprocess (max 500 rows). |

### Web-Only Actions

MCP never exposes destructive or security-sensitive actions. These require a Passkey session at `https://<domain>/`:

- Regenerating the MCP token
- Revoking connected OAuth clients
- Adding or removing Passkeys
- Removing devices
- Toggling query logging or deleting logs
- Deleting the account

## DuckDB SQL Queries

When the `duckdb` CLI is installed (included in the `duckdb` and `full` Docker targets), `query_logs` exposes a read-only view over your Parquet files:

```text
logs(ts TIMESTAMP, device VARCHAR, domain VARCHAR, blocked BOOLEAN, list VARCHAR, source VARCHAR, rule VARCHAR)
```

Each query runs in an isolated in-memory process with a 5-second timeout, 128 MB RAM limit, 2 threads, 500-row cap, 1 MiB output limit, and file access locked strictly to your own log directory.

Example:

```sql
SELECT domain, count(*) AS hits
FROM logs
WHERE blocked AND ts >= now() - INTERVAL 7 DAY
GROUP BY domain
ORDER BY hits DESC
LIMIT 20
```

### Raw Parquet Export

Export a merged ZSTD-compressed Parquet file using your session cookie or MCP Bearer token:

```sh
curl -H "Authorization: Bearer <YOUR_MCP_TOKEN>" \
  "https://blkhole.example.com/api/logs/export?from=2026-12-01&to=2026-12-31" \
  -o blkhole-logs.parquet
```
