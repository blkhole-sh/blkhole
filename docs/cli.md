# Admin CLI

One binary handles both the server (`blkhole serve`) and local administration. While the server is running, admin commands talk to it over a local Unix socket (mode 0600) so changes take effect immediately in memory.

## Global Flags

| Flag | Env var | Default |
|---|---|---|
| `--data-dir <path>` | `BLKHOLE_DATA_DIR` | `~/.config/blkhole` (`/data` in Docker) |
| `--config <path>` | `BLKHOLE_CONFIG` | `<data-dir>/config/config.yml` |
| `--socket <path>` | `BLKHOLE_SOCKET` | `<data-dir>/admin.sock` (`/tmp/blkhole.sock` in Docker) |

## Server

### `blkhole serve`

Starts DNS (DoH, DoT, DoQ), HTTPS/HTTP, MCP, file watching, Parquet log writing, and the admin socket. Holds an exclusive lock on `blkhole.lock`.

```sh
blkhole serve -d blkhole.example.com
blkhole serve -p 8080
```

| Flag | Env var | Description |
|---|---|---|
| `-d <domain>` | `BLKHOLE_DOMAIN` | Standalone HTTPS (Let's Encrypt), DoT/DoQ on 853, private Root CA. |
| `-p <port>` | `BLKHOLE_PORT` | Plain HTTP mode for local development and testing only. |
| `-u <ip:port>` | `BLKHOLE_UPSTREAM` | Upstream DNS resolver (default 9.9.9.9:53). |
| `--block-ipv4 <ip>` | `BLKHOLE_BLOCK_IPV4` | IPv4 returned for blocked A queries (auto-detected in standalone mode). |
| `--block-ipv6 <ip>` | `BLKHOLE_BLOCK_IPV6` | IPv6 returned for blocked AAAA queries (auto-detected in standalone mode). |

### `blkhole status`

Prints uptime, listener URL, user/device/invite counts, and last reload time from the running server.

## Config

### `blkhole config validate`

Checks `config/config.yml` and all `config/users/*/config.yml` files offline with line/column error messages, and fails fast if legacy top-level paths exist in `<data-dir>`. For local list paths it validates path syntax without reading external files.

```sh
blkhole config validate
blkhole config validate --config /etc/blkhole/config.yml
```

### `blkhole config reload` (alias: `reload`)

Reloads `config/config.yml` and local list files in the running server. If validation fails, the active DNS snapshot stays unchanged and the error is returned. Sending SIGHUP to the server process triggers the same reload.

## Users (alias: `u`)

### `blkhole user new [username] [--ttl 24h] [--qr]` (alias: `invite`)

Creates a single-use in-memory invite link (requires a running server). Omit the username for an open invite, or pass one to bind it. Use `--qr` to print a terminal QR code. Cancelling Passkey registration leaves the invite valid until consumed or expired.

```sh
blkhole u new --qr
blkhole u new ari --ttl 48h --qr
```

### `blkhole user list` (alias: `ls`)

Lists users (device count, passkey count, logging state) and active invites. Uses the admin socket when running, or reads from disk offline when stopped and unlocked.

### `blkhole user remove <username>` (alias: `rm`)

Deletes `config/users/<name>/` and `logs/<name>/`, and immediately refuses queries from that user's devices. Offline deletion is allowed only if the exclusive lock on `blkhole.lock` can be acquired.

### `blkhole user reset <username> --auth | --all [--ttl 24h] [--qr]`

Resets credentials or the entire account and prints a new single-use link (requires a running server):

- `--auth`: clears MCP token and Passkeys while keeping device hashes and config intact so DNS keeps working, then issues a recovery link.
- `--all`: removes config, credentials, and logs, then issues a fresh named invite.

```sh
blkhole u reset ari --auth --qr
blkhole u reset ari --all --qr
```
