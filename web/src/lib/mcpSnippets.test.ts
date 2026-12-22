import { describe, expect, test } from "bun:test";
import { buildMCPSnippet } from "./mcpSnippets";

describe("buildMCPSnippet", () => {
	const url = "https://blkhole.sh/mcp";

	test("redacts token when omitted", () => {
		const parsed = JSON.parse(buildMCPSnippet(url));
		expect(parsed.url).toBe(url);
		expect(parsed.transport).toBe("streamable-http");
		expect(parsed.headers.Authorization).toBe("Bearer <YOUR_MCP_TOKEN>");
	});

	test("embeds plaintext token when provided", () => {
		const token = "blk_secret123";
		const parsed = JSON.parse(buildMCPSnippet(url, token));
		expect(parsed.url).toBe(url);
		expect(parsed.transport).toBe("streamable-http");
		expect(parsed.headers.Authorization).toBe(`Bearer ${token}`);
	});
});
