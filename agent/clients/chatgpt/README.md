# blkhole for ChatGPT

## Remote MCP Connector + Project / Custom GPT

> **Prerequisite:** Native remote OAuth 2.1 connectors are tracked in issue #216 and are not yet enabled in this revision (this server currently authenticates `/mcp` via Bearer token only). Until OAuth 2.1 is enabled in standalone HTTPS mode, use a Bearer-token MCP client such as `fx`, Claude Code, or Gemini CLI.

1. Once OAuth 2.1 (#216) is enabled on your standalone HTTPS server, connect `https://<your-blkhole-domain>/mcp` as a remote MCP server in ChatGPT.
2. Create a ChatGPT Project or Custom GPT and add `instructions.md` (if a Custom GPT hits the ~8,000-character instruction limit, attach `instructions.md` as a Knowledge file instead).
3. Ask "set up blkhole" to run onboarding or "verify my blkhole setup" to run MCP checks and receive read-only local diagnostic commands.
