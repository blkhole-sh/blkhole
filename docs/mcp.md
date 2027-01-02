# MCP & Analytics

blkhole exposes a stateless Streamable HTTP MCP server at `https://<domain>/mcp`.

Requests authenticate with either:

- **OAuth 2.1 (PKCE `S256` + Dynamic Client Registration)** — enabled automatically in standalone HTTPS mode for native remote connectors in Claude (web/desktop/mobile) and ChatGPT (web/desktop/mobile).
- **Static Bearer token** (`Authorization: Bearer <token>`) — verified in constant time against the SHA-256 hash in `config/users/<name>/auth.yml`, supported in parallel across all modes for CLI and editor MCP clients.

Every tool is scoped to the authenticated user.

## Connecting an MCP Client

After finishing the invite flow at `/i/<hash>` (or regenerating your token on `/`), use the built-in client selector (`Raw MCP`, `fx`, `Claude`, `ChatGPT`, `Gemini`) on the web setup page to copy or download configs pre-filled with your server's MCP URL, or use the canonical repository distributions under [`agent/clients/`](../agent/clients/).

> **Token handling:** Static Bearer tokens are revealed only once on invite completion and token regeneration. Persistent web setup views, client tab switches, and downloaded files always use `<YOUR_MCP_TOKEN>` as a placeholder.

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

### Raw MCP (Generic Streamable HTTP / Static Bearer Token)

Configure any MCP client that supports Streamable HTTP and custom headers:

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

### fx

- Artifacts: [`agent/clients/fx/`](../agent/clients/fx/) (`profile.json`, `prompt.md`, `mcp.json`, and `README.md`).
- Copy `profile.json` and `prompt.md` into `~/.fx/agents/blkhole/`, add the `blkhole` server entry from `mcp.json` to `~/.fx/mcp.json` with your MCP URL and Bearer token, and run `fx --profile blkhole`.

### Claude (Claude Code, Web, Desktop, Mobile)

- Artifacts: [`agent/clients/claude/`](../agent/clients/claude/) (see [`agent/clients/claude/README.md`](../agent/clients/claude/README.md)).
- **Claude Code:** copy the plugin bundle (`.claude-plugin/plugin.json`, `agents/blkhole.md`, `skills/onboarding/SKILL.md`, `skills/verify/SKILL.md`, `.mcp.json`) to a private directory outside the repository so `just agent-sync` never overwrites your credentials, then replace both `https://<your-blkhole-domain>/mcp` (or download `.mcp.json` pre-filled from the web setup page) and `<YOUR_MCP_TOKEN>` in `.mcp.json` (or run `claude mcp add --transport http blkhole https://<domain>/mcp --header "Authorization: Bearer <YOUR_MCP_TOKEN>"`).
- **Claude Web / Desktop / Mobile:** in standalone HTTPS mode, add `https://<domain>/mcp` as a remote MCP connector (OAuth 2.1 discovery and Dynamic Client Registration run automatically; in local HTTP mode use Claude Code or another Bearer-token client) and paste [`agent/clients/claude/project-instructions.md`](../agent/clients/claude/project-instructions.md) into a Claude Project.

### ChatGPT

- Artifacts: [`agent/clients/chatgpt/instructions.md`](../agent/clients/chatgpt/instructions.md) and [`agent/clients/chatgpt/README.md`](../agent/clients/chatgpt/README.md).
- In standalone HTTPS mode, connect `https://<domain>/mcp` as a remote MCP connector via OAuth 2.1 (in local HTTP mode, use a Bearer-token client such as `fx`, Claude Code, or Gemini CLI). Add `instructions.md` to a ChatGPT Project or Custom GPT (attach as a Knowledge file if a Custom GPT hits the ~8,000-character instruction limit).

### Gemini (Gemini CLI & Gemini Gems)

- Artifacts: [`agent/clients/gemini/`](../agent/clients/gemini/) (`gemini-extension.json`, `GEMINI.md`, `skills/onboarding/SKILL.md`, `skills/verify/SKILL.md`, and `gem-instructions.md`).
- **Gemini CLI:** copy the extension directory (`gemini-extension.json` + `GEMINI.md` + `skills/`) outside the repository before filling in your MCP URL (or downloading the pre-filled `gemini-extension.json` from the web setup page) and Bearer token, then register it with `gemini extensions link /path/to/copied-extension` and restart Gemini CLI.
- **Gemini Gems:** paste [`agent/clients/gemini/gem-instructions.md`](../agent/clients/gemini/gem-instructions.md) into your Gem instructions. Without an attached MCP server, Gems provide local-only guidance and copy-paste diagnostic commands rather than live MCP tool checks; use Gemini CLI for live MCP management.

All client artifacts under `agent/clients/` are generated from canonical [`agent/persona.md`](../agent/persona.md), [`agent/instructions.md`](../agent/instructions.md), [`agent/skills/onboarding/SKILL.md`](../agent/skills/onboarding/SKILL.md), and [`agent/skills/verify/SKILL.md`](../agent/skills/verify/SKILL.md) via `go generate ./agent/...` (or `just agent-sync`) and verified in CI by `internal/agent/sync_test.go`.

## Onboarding Prompt

The server provides an `onboarding` prompt (typically invoked as `/onboarding`, or triggered naturally by asking to "set up blkhole") and sends blkhole's canonical persona and instructions via MCP `ServerOptions.Instructions`. Onboarding moves strictly one step and one question per turn: it inspects available lists silently with `get_config`, sets your timezone, discusses focus goals, adds your first device (including Apple `.mobileconfig` download links and QR codes), configures baseline/lists/schedules, and verifies live DNS traffic with `get_logs` and `check_domain`.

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
