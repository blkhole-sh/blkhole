# blkhole for ChatGPT

## Remote MCP Connector + Project / Custom GPT

1. In standalone HTTPS mode, connect `https://<your-blkhole-domain>/mcp` as a remote MCP connector in ChatGPT (OAuth 2.1 discovery and Passkey consent run automatically; in local HTTP mode, use a Bearer-token client such as `fx`, Claude Code, or Gemini CLI).
2. Create a ChatGPT Project or Custom GPT and add `instructions.md` (if a Custom GPT hits the ~8,000-character instruction limit, attach `instructions.md` as a Knowledge file instead).
3. Ask "set up blkhole" to run onboarding or "verify my blkhole setup" to run MCP checks and receive read-only local diagnostic commands.
