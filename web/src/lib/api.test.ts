import { describe, expect, test } from "bun:test";
import { getQuote } from "./api";

describe("api", () => {
	test("exports getQuote", () => {
		expect(typeof getQuote).toBe("function");
	});
});
