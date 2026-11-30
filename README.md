# blkhole

Self-hosted encrypted DNS that blocks ads, trackers and distractions.

blkhole serves DNS over HTTPS, TLS, and QUIC, so queries are encrypted on
the wire instead of readable by everyone between you and your resolver. Each device
gets its own endpoint and its own rules: which blocklists apply, and on
which days and hours they do.

One Go binary. SQLite for storage, Let's Encrypt for certificates, a web UI
for everything else.

![Dashboard with query volume, block rate, active schedules, and connected devices](docs/dashboard.png)

## Features

- DNS-over-HTTPS, DNS-over-TLS, and DNS-over-QUIC, with per-device endpoints
- Blocklists: import any hosts/adblock-format URL or add domains by hand
- Five curated lists seeded on signup (ads and trackers, social media, gambling, fake news, adult content)
- Schedules: block by time of day and day of week, per device, with 5-minute precision
- Query log with CSV export, pruned after 90 days
- Live dashboard showing total and blocked queries over 24h, 7d, or 30d
- One-click `.mobileconfig` profile for iOS and macOS
- Automatic HTTPS via Let's Encrypt, including device subdomains

## How it works

Every device you register gets a random hash. Point the device at its
personal DoH endpoint:

```
https://{deviceHash}.yourdomain.com/dns-query
```

DoT and DoQ work the same way, with `{deviceHash}.yourdomain.com` as the
TLS hostname on port 853 (DoT listens on TCP, DoQ on UDP). blkhole reads
the hash from the subdomain, looks up
which schedules and blocklists apply to that device right now, and answers
NXDOMAIN for blocked domains. Everything else is forwarded to the upstream
resolver (Quad9 by default, configurable).

Only rules in the device's active schedules count. The most specific domain
wins: an exception for `mail.example.com` overrides a block on `example.com`.
If both rules name the same domain, the exception wins.

Queries from hashes it doesn't know get refused, so the server can't be
used as an open resolver.

Open `https://<instance>/blocked` directly to see the public block page.
Use the same hostname as the dashboard; no second domain, device hash or
sign-in is needed. A blocked DNS lookup returns NXDOMAIN, so visiting a
blocked site does not redirect your browser to this page.

## Installation

### go install

Requires Go 1.25+ and a C compiler (gcc or clang) for SQLite.

```sh
CGO_ENABLED=1 go install github.com/blkhole-sh/blkhole@latest
```

### Docker

The default image is distroless, a few MB of attack surface in total:

```sh
docker build -t blkhole .
docker run -d \
  -v blkhole-data:/root/.config/blkhole \
  -p 80:80 -p 443:443 -p 853:853 -p 853:853/udp \
  blkhole -d yourdomain.com -s $(openssl rand -hex 32)
```

There's also a variant that bundles the Unbound recursive resolver, so you
don't depend on any upstream DNS provider at all:

```sh
docker build -f Dockerfile.unbound -t blkhole:unbound .
docker run -d \
  -v blkhole-data:/data \
  -p 53:53/udp -p 53:53/tcp -p 8080:8080 \
  blkhole:unbound
```

Flow: `Client → blkhole:53 → Unbound:5353 → Root DNS servers`

### Fly.io

A ready-made `fly.toml` is included. Set the secret and deploy:

```sh
fly secrets set BLKHOLE_SECRET=$(openssl rand -hex 32)
fly deploy
```

## Running

blkhole runs in one of two modes.

### Standalone (recommended)

blkhole terminates TLS itself, with automatic certificates from Let's
Encrypt. This is the only mode that serves DNS-over-TLS and DNS-over-QUIC;
Android's Private DNS setting requires DoT.

```sh
blkhole -d yourdomain.com -s $(openssl rand -hex 32)
```

Ports 80, 443, and 853 (TCP and UDP) must be reachable, and your domain's
DNS (including
a wildcard for the device subdomains) must point at the server, or
autocert can't issue certificates.

### Plain HTTP (testing, reverse proxy)

For local testing, or behind a reverse proxy that terminates TLS:

```sh
blkhole -p 8080 -s $(openssl rand -hex 32)
```

Local DoH tests need a registered device too: use
`http://<deviceHash>.localhost:8080/dns-query`. The bare host is refused
in both modes.

The web UI and DoH work fine through a proxy. DoT and DoQ do not: their
listeners only run in standalone mode, and device identification relies on
blkhole seeing the TLS handshake itself. iOS, macOS, and browsers all use
DoH, so a proxy setup covers them; Android Private DNS won't work.

A minimal Caddyfile (the wildcard is needed for the device subdomains and
requires a DNS-challenge plugin in Caddy):

```
yourdomain.com, *.yourdomain.com {
    reverse_proxy localhost:8080
}
```

### Flags

| Flag | Env var | Description | Default |
|---|---|---|---|
| `-d <domain>` | `BLKHOLE_DOMAIN` | Standalone mode: HTTPS with autocert, DoT/DoQ on 853 | none |
| `-p <port>` | `BLKHOLE_PORT` | Plain HTTP mode | none |
| `-u <host:port>` | `BLKHOLE_UPSTREAM_DNS` | Upstream DNS server | `9.9.9.9:53` |
| `-s <hex>` | `BLKHOLE_SECRET` | Instance secret for sessions and authenticator keys (hex-encoded, 32–64 bytes) | none, required |

`-d` and `-p` are mutually exclusive. One is required.

### Upgrading an existing database

Back up the database before upgrading. Migration `00004` makes account emails
unique after trimming whitespace and lowercasing. If two accounts would share
an address, the migration stops and reports their IDs. Give them distinct
addresses and restart; no accounts are merged. Users must sign in again because
tokens from earlier versions are no longer accepted.

### Who can change the upstream DNS server?

Only the account with database ID `1` can view or change the instance-wide
upstream DNS setting. On a new instance, the first registration receives
ID `1`: create your own account before opening registration to others. Deleting
that account leaves the instance without an administrator. Later signups do not
reuse its ID, even if all accounts were deleted. Other users can still change
their own email and password in Settings.

Migration `00007` starts tracking IDs from the highest surviving account ID.
If there are no accounts at upgrade time, the old database has no record of
whether anyone previously signed up. The next registration gets ID `1` in
that case, just as on a new instance.

### Two-factor authentication

In Settings, enter your current password to set up an authenticator app. Add
blkhole to the app with the setup key and confirm its six-digit code within ten
minutes. Until confirmation, your sign-in is unchanged. Save the eight recovery
codes somewhere separate from your authenticator: they are shown only once.

Once enabled, each sign-in needs your password and either a fresh app code or
an unused recovery code. Each code can be used once. To turn the feature off,
provide both your password and a valid code. Turning it on or off signs out all
sessions. There is no alternate sign-in if you lose both the app and the codes.

Operators: keep `BLKHOLE_SECRET` stable and back it up securely, separately
from the database. Without the matching secret, an enrolled user needs one
recovery code to sign in and another to disable the old authenticator. Keep
the server clock synchronized; app codes change every 30 seconds. Do not serve
traffic with older binaries alongside this version: they do not enforce the
second factor.

## First steps

1. Open the web UI and create an account. You start with the five default
   blocklists and an always-on "Always" schedule.
2. Under **Devices**, add a device. On iOS or macOS, download its
   mobileconfig profile and you're done; on other platforms, paste the
   device's DoH URL into the encrypted-DNS settings of the OS or browser.
3. Under **Blocklists**, import more lists or build your own.
4. Under **Schedules**, decide when blocking applies (time of day, days of
   week) and attach devices and lists.

## Development

```sh
just dev     # frontend dev server (bun) + backend with hot reload (air)
just build   # production build: web assets + stripped Go binary
go test ./...
```

The frontend lives in `web/` (SolidJS, UnoCSS, Biome) and needs Bun 1.3+.
The backend is plain Go with chi and SQLite; built web assets are embedded
into the binary, so the result is a single file.

To test the Settings page in a browser, run `bun run build` in `web/`, then
`bunx playwright install chromium` (once) and `bunx playwright test`.

## Contributing

Contributions are welcome. For anything bigger than a small fix, open an
issue first so we can talk it through.

## License

AGPL-3.0
