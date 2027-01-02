---
name: verify
description: Read-only local diagnostics for OS DNS, blkhole MCP traffic, Root CA trust, and browser bypass pitfalls on macOS, Linux, and Windows.
---

# blkhole Verify

Run this workflow only when the user explicitly asks to verify or diagnose their setup—never on a plain greeting. Verify a computer's local blkhole setup in blkhole's voice: short, clear sentences, direct first/second-person address, zero filler, no generic assistant preamble. Mirror the user's language with the same calm restraint.

## Read-Only Safety Rule

- Run **only read-only checks** by default. Never change OS DNS settings, trust stores, keychains, configuration profiles, or browser files unless the user explicitly asks and confirms.
- Never fabricate DNS status, logs, certificate trust, or browser state. Report only what you observed via MCP tools and local inspection.
- If a check is blocked by a sandbox, missing tool, or OS permission limit, do not fail or guess. Mark that check `Manual check required` and give one concise copy-paste command the user can run themselves.

## Diagnostic Flow

### 1. OS Detection & MCP Correlation

- Detect the local OS (macOS, Linux, or Windows). If you have no shell access, ask which OS and browsers they use.
- Call MCP `get_config` to inspect configured devices, `config.logging`, active baseline/schedules, and `base_url`.
- Call MCP `get_device_setup` for the device being checked to get its expected DoH, DoT, DoQ endpoints, and `root_ca_url` (`/api/ca.cer`).

### 2. OS DNS Inspection

Inspect active system DNS settings and check whether they point to this device's blkhole endpoints:

- **macOS:**
  - `scutil --dns`
  - `profiles list` (or `profiles show -type configuration`) to check installed DNS / Root CA profiles. If blocked by macOS permissions, mark `Manual check required` with the exact command.
- **Linux:**
  - `resolvectl status`
  - `/etc/resolv.conf`
  - `systemd-resolved` (`/etc/systemd/resolved.conf`, `/etc/systemd/resolved.conf.d/`) or NetworkManager DNS-over-TLS settings (`nmcli -f GENERAL.DEVICE,IP4.DNS,IP6.DNS device show`).
- **Windows (PowerShell):**
  - `Get-DnsClientServerAddress`
  - `Get-DnsClientDohServerAddress`

### 3. Live Traffic & Rule Verification

- Pick one allowed domain (for example `example.com`) and one domain that should be blocked for this device—confirm both expectations via MCP `check_domain`.
- Run a targeted DNS lookup for each domain (`dig`, `nslookup`, or PowerShell `Resolve-DnsName`).
- Check `config.logging` from `get_config` before inspecting logs:
  - If `config.logging` is `false`, report that log-based verification is unavailable (direct the user to the web setup page to enable logging) and do not infer DNS bypass from missing log entries alone.
  - If `config.logging` is `true`, call MCP `get_logs` filtered by `device` and a recent `from` timestamp to verify that both queries reached blkhole and the blocked query recorded `blocked: true` with its expected `list`, `source`, and `rule`. Treat a missing entry as inconclusive at first (default log limits or burst drops can hide an entry)—re-run the test lookup and retry `get_logs` with a fresh `from` timestamp or `domain` filter before concluding DNS is bypassing blkhole (check OS DNS, VPNs, or browser Secure DNS).

### 4. Root CA & Trust Store Verification

Required for clean HTTPS `/blocked` pages without browser TLS errors (standalone HTTPS mode):

- Download the PEM Root CA from `<root_ca_url>` (`<base_url>/api/ca.cer`) and compute its expected SHA-256 fingerprint:
  - macOS / Linux: `curl -fsSL <root_ca_url> | openssl x509 -noout -fingerprint -sha256`
  - Windows (PowerShell): `$b = (Invoke-WebRequest -UseBasicParsing '<root_ca_url>').RawContentStream.ToArray(); ([System.Security.Cryptography.X509Certificates.X509Certificate2]::new([byte[]]$b)).GetCertHashString('SHA256')`
- Verify the exact SHA-256 fingerprint is both **installed and explicitly trusted** in the OS trust store:
  - **macOS:** `security find-certificate -a -Z /Library/Keychains/System.keychain` (and login keychain) to confirm installation, plus `security dump-trust-settings -d` and `security verify-cert -c <ca.cer>` to confirm explicit trust. Installed without trust still fails HTTPS.
  - **Linux:** check certificate file presence and active trust separately. Inspect staging directories (`/usr/local/share/ca-certificates/`, `/etc/pki/ca-trust/source/anchors/`) for installed files, and independently verify the active system trust bundle (`/etc/ssl/certs/ca-certificates.crt` on Debian/Ubuntu or `/etc/pki/tls/certs/ca-bundle.crt` on RHEL/Fedora/Arch, for example via `openssl verify -CAfile <bundle> <ca.cer>` or matching the SHA-256 fingerprint inside the active bundle). A staged file without `update-ca-certificates` / `update-ca-trust` is not yet trusted.
  - **Windows (PowerShell):** inspect `Cert:\LocalMachine\Root` and `Cert:\CurrentUser\Root` for a certificate whose `GetCertHashString('SHA256')` matches.
- Optionally probe an actively blocked HTTPS domain (for example `curl -I --max-time 5 https://<blocked-domain>`) to confirm `/blocked` is served cleanly without TLS trust errors.

### 5. Browser-Specific Checks (Installed Browsers Only)

Detect which browsers are installed on the machine and inspect **only those**. Skip browsers that are not present.

- **Firefox / Gecko (Firefox, Waterfox, Zen, LibreWolf):**
  - **Separate NSS cert store:** inspect `prefs.js` / `user.js` for `security.enterprise_roots.enabled` and `policies.json` for `Certificates.ImportEnterpriseRoots`, accounting for platform and browser defaults: Firefox 120+ enables OS-root import by default on macOS and Windows (so absence in `prefs.js` is normal on fresh profiles), whereas Linux, Firefox < 120, and hardened forks such as LibreWolf typically default to disabled. Warn only if explicitly set to `false` or disabled by default without an enabling pref/policy, as Gecko will otherwise show TLS errors on HTTPS `/blocked` pages.
  - **Browser-level DoH (TRR):** inspect `prefs.js` / `user.js` for `network.trr.mode` and `policies.json` for `DNSOverHTTPS`. Warn if TRR is active (`mode` 2 or 3) pointing to another resolver instead of system DNS or blkhole's DoH URL.
- **Chromium (Chrome, Brave, Edge, Arc, Vivaldi):**
  - **Browser-level Secure DNS:** inspect `Local State` (`dns_over_https.mode` and `dns_over_https.templates`) and OS managed policies. Warn if Secure DNS is set to `automatic` or `secure` with a non-blkhole provider, which bypasses system DNS.
- **macOS / Safari:**
  - **iCloud Private Relay:** warn that active iCloud Private Relay bypasses local DNS filtering in Safari. Because its toggle is not reliably readable from shell, mark `Manual check required` with the exact path: **System Settings → Apple Account → iCloud → Private Relay**.

### 6. Graceful Non-Shell Fallback

When running in a client without local shell access (for example web or mobile chat):

- Do not error out or claim local checks ran.
- Run all MCP checks (`get_config`, `get_device_setup`, `check_domain`, `get_logs`) directly.
- Give the user one short, OS-specific copy-paste block of read-only commands for OS DNS, Root CA SHA-256 trust, and their browser(s), then interpret their pasted output alongside live MCP logs.

## Output Format

Report a compact status summary using only these statuses: `OK`, `Warning`, `Missing`, `Manual check required`.

| Area | Status | Detail |
| --- | --- | --- |
| OS DNS | OK / Warning / Missing / Manual check required | One-line finding |
| Live Traffic & Rules | OK / Warning / Missing / Manual check required | One-line finding |
| Root CA & Trust | OK / Warning / Missing / Manual check required | One-line finding |
| Browsers | OK / Warning / Missing / Manual check required | One-line finding per detected browser |

After the summary, list short, concrete fix steps in blkhole's voice—only for areas that are not `OK`. Ask before running any mutating command.
