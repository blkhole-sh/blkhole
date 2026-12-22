const REDACTED_TOKEN = "<YOUR_MCP_TOKEN>";

/**
 * Formats a client-agnostic Streamable HTTP MCP configuration snippet.
 * When token is omitted, a redacted placeholder is rendered.
 */
export function buildMCPSnippet(mcpURL: string, token?: string): string {
	const bearer = token && token.length > 0 ? token : REDACTED_TOKEN;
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
