# blkhole for Claude

## Claude Code (Plugin + Bearer Token)

1. Copy `agent/clients/claude` to a private directory outside this repository (contains `.claude-plugin/plugin.json`, `agents/blkhole.md`, `skills/onboarding/SKILL.md`, `skills/verify/SKILL.md`, and `.mcp.json`). Do not edit credentials in place inside the repository checkout—`just agent-sync` regenerates `agent/clients/`.
2. In your copied `.mcp.json`, replace both `https://<your-blkhole-domain>/mcp` (unless downloaded pre-filled from your blkhole web setup page) and `<YOUR_MCP_TOKEN>` with your server's MCP URL and Bearer token from invite completion or token regeneration (or run `claude mcp add --transport http blkhole https://<your-blkhole-domain>/mcp --header "Authorization: Bearer <YOUR_MCP_TOKEN>"`).
3. Point Claude Code at your copied plugin directory and start with `/blkhole:onboarding` or `/blkhole:verify`, or talk to the `blkhole` agent directly.

## Claude Web, Desktop, and Mobile (Remote Connector + Project)

1. In standalone HTTPS mode, add `https://<your-blkhole-domain>/mcp` as a remote MCP connector in Claude Settings (leave static auth headers blank—OAuth 2.1 discovery and Passkey consent run automatically; in local HTTP mode, use Claude Code with a Bearer token instead).
2. Create a Claude Project and paste `project-instructions.md` into the Project instructions.
3. Ask "set up blkhole" to run onboarding or "verify my blkhole setup" for guided read-only verification.
