# Admin CLI Reference

`blkhole` is a single binary that runs both the server (`blkhole serve`) and all local administrative commands.

When the server is running, admin commands talk to it over the local Unix domain socket (`admin.sock`, permissions `0600`, overridable via `--socket` / `BLKHOLE_SOCKET`) so mutations apply in-process and update RAM/DNS snapshots immediately.

## Global Flags

Every command accepts path overrides (also configurable via environment variables):

| Flag | Env var | Default | Description |
|---|---|---|---|
| `--data-dir <path>` | `BLKHOLE_DATA_DIR` | `~/.config/blkhole` (`/data` in Docker) | Instance data directory. |
| `--config <path>` | `BLKHOLE_CONFIG` | `<data-dir>/config.yml` | Path to `config.yml`. |
| `--socket <path>` | `BLKHOLE_SOCKET` | `<data-dir>/admin.sock` (`/tmp/blkhole.sock` in Docker) | Local Unix socket path for Admin IPC. |

---

## Commands

### `blkhole serve`

Starts the DNS (DoH, DoT, DoQ), HTTPS/HTTP, MCP, `fsnotify` watcher, Parquet log writer, and `admin.sock` IPC servers. Acquires an exclusive `flock` on `<data-dir>/blkhole.lock`.

```sh
blkhole serve -d blkhole.example.com
blkhole serve -p 8080
```

| Flag | Env var | Description |
|---|---|---|
| `-d <domain>` | `BLKHOLE_DOMAIN` | Standalone mode: Let's Encrypt HTTPS, DoT/DoQ on 853, private Root CA. |
| `-p <port>` | `BLKHOLE_PORT` | Plain HTTP mode for local development and testing only (`localhost`). |
| `-u <ip:port>` | `BLKHOLE_UPSTREAM` | Upstream DNS resolver (default `9.9.9.9:53`). |
| `--block-ipv4 <ip>` | `BLKHOLE_BLOCK_IPV4` | Synthetic IPv4 for blocked `A` queries (auto-detected in standalone mode). |
| `--block-ipv6 <ip>` | `BLKHOLE_BLOCK_IPV6` | Synthetic IPv6 for blocked `AAAA` queries (auto-detected in standalone mode). |

---

### `blkhole status`

Queries the running server over `admin.sock` and prints uptime, listener mode/URL, loaded user/device/invite counts, and last config reload time.

```sh
blkhole status
```

---

### `blkhole config validate`

Parses and validates `config.yml` and all existing `users/*.yml` files completely offline, reporting line/column context on YAML syntax or schema errors (for local list references, it validates the configured path syntax without reading the external list file).

```sh
blkhole config validate
blkhole config validate --config /etc/blkhole/config.yml
```

### `blkhole config reload` (alias: `blkhole reload`)

Triggers an immediate reload of `config.yml` and local list files in the running server via `admin.sock`. If validation fails, the running server keeps the last valid DNS snapshot active and returns the error.

```sh
blkhole config reload
blkhole reload
```

Sending `SIGHUP` to the `blkhole serve` process triggers the same reload (useful for single-file Docker mounts where `inotify` events do not fire).

---

### `blkhole user` (alias: `blkhole u`)

#### `blkhole user new [username] [--ttl 24h] [--qr]` (alias: `invite`)

Creates a single-use RAM-only invite link. Requires a running server.

- Omit `[username]` to create an **open invite** (the user picks their own username on `/i/<hash>`).
- Pass `[username]` to create a **named invite** bound to that username.
- Pass `--qr` to print a compact scannable Unicode QR code in the terminal.
- Cancelling the Passkey prompt before completion leaves the invite usable until consumed or expired.

```sh
blkhole u new --qr
blkhole u new ari --ttl 48h --qr
```

#### `blkhole user list` (alias: `ls`)

Lists registered users (device count, passkey count, logging state) and active RAM invites.

- Connects to `admin.sock` when the server is running.
- Falls back to offline disk read when the server is stopped and `blkhole.lock` is free.

```sh
blkhole u ls
```

#### `blkhole user remove <username>` (alias: `rm`)

Permanently deletes a user's `users/<name>.yml`, `users/<name>.auth.yml`, and `logs/<name>/`. When the server is running, the live DNS snapshot updates immediately so the user's device hashes return `REFUSED`.

- Connects to `admin.sock` when the server is running.
- Falls back to safe offline deletion only if a non-blocking exclusive `flock` on `blkhole.lock` succeeds. If `blkhole.lock` is held while `admin.sock` is unreachable, refuses to touch disk and exits with an error.

```sh
blkhole u rm ari
```

#### `blkhole user reset <username> --auth | --all [--ttl 24h] [--qr]`

Resets a user's credentials or entire account and prints a single-use RAM recovery/invite link. Requires a running server.

- `--auth`: clears `mcp_token` and `webauthn.passkeys` in `users/<name>.auth.yml` while preserving `devices` hashes, `webauthn.user_id`, and `users/<name>.yml` (existing devices keep DNS working without interruption), then issues a recovery link.
- `--all`: deletes `users/<name>.yml`, `users/<name>.auth.yml`, and `logs/<name>/`, updates the DNS snapshot immediately, and issues a fresh named invite link.

```sh
blkhole u reset ari --auth --qr
blkhole u reset ari --all --qr
```
