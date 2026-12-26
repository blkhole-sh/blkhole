# blkhole for Claude

## Claude Code (Plugin + Bearer Token)

1. Point Claude Code at `agent/clients/claude` (contains `.claude-plugin/plugin.json`, `agents/blkhole.md`, `skills/onboarding/SKILL.md`, `skills/verify/SKILL.md`, and `.mcp.json`).
2. Replace `<YOUR_MCP_TOKEN>` in `.mcp.json` with your Bearer token from invite completion or token regeneration (or run `claude mcp add --transport http blkhole https://<your-blkhole-domain>/mcp --header "Authorization: Bearer <YOUR_MCP_TOKEN>"`).
3. Start with `/onboarding` or `/verify`, or talk to the `blkhole` agent directly.

## Claude Web, Desktop, and Mobile (Remote Connector + Project)

1. Add `https://<your-blkhole-domain>/mcp` as a remote MCP connector in Claude Settings (uses OAuth 2.1 when enabled on your server — see issue #216).
2. Create a Claude Project and paste `project-instructions.md` into the Project instructions.
3. Ask "set up blkhole" to run onboarding or "verify my blkhole setup" for guided read-only verification.
