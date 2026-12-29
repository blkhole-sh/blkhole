# blkhole for fx

## Agent Profile + Bearer Token

1. Copy `profile.json` and `prompt.md` into `~/.fx/agents/blkhole/`. Do not edit credentials in place inside the repository checkout—`just agent-sync` regenerates `agent/clients/`.
2. Add the `blkhole` entry from `mcp.json` to `~/.fx/mcp.json`, replacing both `https://<your-blkhole-domain>/mcp` (unless downloaded pre-filled from your blkhole web setup page) and `<YOUR_MCP_TOKEN>` with your server's MCP URL and Bearer token.
3. Start with `fx --profile blkhole` and ask to set up or verify blkhole.
