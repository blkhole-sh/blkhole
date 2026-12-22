export type MCPClientTab = "claude" | "codex" | "cursor" | "json";

export const MCP_CLIENT_TABS: readonly { id: MCPClientTab; label: string }[] = [
	{ id: "claude", label: "Claude Code" },
	{ id: "codex", label: "Codex" },
	{ id: "cursor", label: "Cursor" },
	{ id: "json", label: "JSON" },
];

const REDACTED_TOKEN = "<YOUR_MCP_TOKEN>";

/**
 * Formats copy-ready MCP configuration snippets for the selected agent client.
 * When token is omitted, a redacted placeholder is rendered.
 */
export function buildMCPSnippet(
	tab: MCPClientTab,
	mcpURL: string,
	token?: string,
): string {
	const bearer = token && token.length > 0 ? token : REDACTED_TOKEN;
	switch (tab) {
		case "claude":
			return `claude mcp add --transport http blkhole ${mcpURL} --header "Authorization: Bearer ${bearer}"`;
		case "codex":
			return `[mcp_servers.blkhole]\nurl = "${mcpURL}"\nhttp_headers = { Authorization = "Bearer ${bearer}" }`;
		case "cursor":
			return JSON.stringify(
				{
					mcpServers: {
						blkhole: {
							url: mcpURL,
							headers: {
								Authorization: `Bearer ${bearer}`,
							},
						},
					},
				},
				null,
				2,
			);
		case "json":
			return JSON.stringify(
				{
					url: mcpURL,
					transport: "streamable-http",
					headers: {
						Authorization: `Bearer ${bearer}`,
					},
				},
				null,
				2,
			);
	}
}
