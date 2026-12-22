import { afterEach, describe, expect, mock, test } from "bun:test";
import { ApiError, deleteDevice, getInvite, getMe, setLogging } from "./api";

const originalFetch = globalThis.fetch;

afterEach(() => {
	globalThis.fetch = originalFetch;
});

describe("v0.2 API client", () => {
	test("decodes JSON responses and includes credentials", async () => {
		const spy = mock(async (_input: unknown, init?: RequestInit) => {
			expect(init?.credentials).toBe("include");
			return new Response(
				JSON.stringify({ mode: "open", domain: "blkhole.sh" }),
				{ status: 200, headers: { "Content-Type": "application/json" } },
			);
		});
		globalThis.fetch = spy as unknown as typeof fetch;

		const invite = await getInvite("abc123");
		expect(invite).toEqual({ mode: "open", domain: "blkhole.sh" });
	});

	test("throws ApiError with backend message on non-2xx responses", async () => {
		globalThis.fetch = mock(
			async () =>
				new Response(JSON.stringify({ error: "unauthorized" }), {
					status: 401,
					headers: { "Content-Type": "application/json" },
				}),
		) as unknown as typeof fetch;

		try {
			await getMe();
			expect.unreachable("expected getMe to throw");
		} catch (err) {
			expect(err).toBeInstanceOf(ApiError);
			expect((err as ApiError).status).toBe(401);
			expect((err as ApiError).message).toBe("unauthorized");
		}
	});

	test("sends PUT and DELETE requests cleanly", async () => {
		const calls: { url: string; method: string | undefined; body: unknown }[] =
			[];
		globalThis.fetch = mock(async (input: unknown, init?: RequestInit) => {
			calls.push({
				url: String(input),
				method: init?.method,
				body: init?.body,
			});
			return new Response(JSON.stringify({ logging: false, deleted: true }), {
				status: 200,
			});
		}) as unknown as typeof fetch;

		await setLogging(false);
		await deleteDevice("iphone");

		expect(calls).toEqual([
			{ url: "/api/logging", method: "PUT", body: '{"enabled":false}' },
			{ url: "/api/devices/iphone", method: "DELETE", body: undefined },
		]);
	});
});
