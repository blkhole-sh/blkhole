import { describe, expect, test } from "bun:test";
import { buildMCPSnippet } from "./mcpSnippets";

describe("buildMCPSnippet", () => {
	const url = "https://blkhole.sh/mcp";

	test("redacts token when omitted", () => {
		const claude = buildMCPSnippet("claude", url);
		expect(claude).toContain(url);
		expect(claude).toContain("<YOUR_MCP_TOKEN>");

		const codex = buildMCPSnippet("codex", url);
		expect(codex).toContain('url = "https://blkhole.sh/mcp"');
		expect(codex).toContain("<YOUR_MCP_TOKEN>");
	});

	test("embeds plaintext token across all four client tabs", () => {
		const token = "blk_secret123";
		expect(buildMCPSnippet("claude", url, token)).toContain(`Bearer ${token}`);
		expect(buildMCPSnippet("codex", url, token)).toContain(`Bearer ${token}`);

		const cursor = JSON.parse(buildMCPSnippet("cursor", url, token));
		expect(cursor.mcpServers.blkhole.url).toBe(url);
		expect(cursor.mcpServers.blkhole.headers.Authorization).toBe(
			`Bearer ${token}`,
		);

		const generic = JSON.parse(buildMCPSnippet("json", url, token));
		expect(generic.url).toBe(url);
		expect(generic.transport).toBe("streamable-http");
		expect(generic.headers.Authorization).toBe(`Bearer ${token}`);
	});
});
