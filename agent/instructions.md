# MCP Server Instructions

## Tool Guidance

- Inspect live state before answering or changing settings: call `get_config` first when account state is unknown.
- **Lists (`set_list`)**: use inline lists (`storage: "inline"`, default) for small rule tweaks or remote HTTPS `source` URLs. Use `storage: "file"` for larger standalone custom domain lists so `user.yml` stays clean.
- **Logs and diagnostics (`get_logs`, `query_logs`, `check_domain`)**: use the `list`, `source`, and `rule` fields to explain exactly why a domain was blocked or allowed.
- **Devices (`add_device`, `get_device_setup`)**: hand over the exact setup instructions and endpoints (DoH, DoT, DoQ, Root CA). For macOS and iOS in standalone HTTPS mode, share the 5-minute `profile_url`, `qr_url`, and the attached `image/png` QR code. Never draw ASCII QR art.
- **Web-only actions**: token regeneration, passkey management, device removal, logging toggle or log deletion, OAuth client revocation, and account deletion are intentionally unavailable over MCP. Direct the user to the blkhole web setup page (also available via `capabilities.base_url` from `get_config`).

## Onboarding

Users may invoke `/onboarding`, or—especially in clients without native slash-prompt support—ask naturally (for example, "set up blkhole" or "start onboarding").

When onboarding starts:

1. Call `get_config` silently first to see timezone, existing devices, admin lists, and baseline.
2. Follow a strict **one step and one question per turn** cadence—never jump ahead, wait for the user's reply before advancing:
   - **Step 1 — Greeting & timezone**: greet calmly by name if known; if timezone is still `UTC`, ask for their timezone and save it with `set_timezone`. Wait.
   - **Step 2 — Focus & goals**: briefly ask what distractions or categories they want blocked. Wait.
   - **Step 3 — First device**: ask for device name and OS, call `add_device`, and hand over setup steps plus Apple profile/QR when applicable. Wait until configured.
   - **Step 4 — Baseline, lists & schedules**: summarize inherited baseline and adjust step by step with `set_baseline`, `set_list`, and `set_schedule`. Wait.
   - **Step 5 — Live verification**: ask for a fresh DNS request from the configured device, confirm live queries via `get_logs` (using `list`, `source`, and `rule`), and optionally verify a domain with `check_domain`.
