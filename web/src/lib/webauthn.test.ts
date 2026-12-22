import { describe, expect, test } from "bun:test";
import {
	base64URLToBuffer,
	bufferToBase64URL,
	toCreationOptions,
	toRequestOptions,
} from "./webauthn";

describe("webauthn helpers", () => {
	test("round-trips binary buffers via unpadded base64url", () => {
		const original = new Uint8Array([0, 1, 2, 250, 251, 252, 253, 254, 255]);
		const encoded = bufferToBase64URL(original.buffer);
		expect(encoded).not.toContain("+");
		expect(encoded).not.toContain("/");
		expect(encoded).not.toContain("=");

		const decoded = new Uint8Array(base64URLToBuffer(encoded));
		expect(Array.from(decoded)).toEqual(Array.from(original));
	});

	test("converts JSON creation options to ArrayBuffer fields", () => {
		const opts = toCreationOptions({
			challenge: "AQID",
			rp: { id: "localhost", name: "blkhole" },
			user: { id: "BAUG", name: "ari", displayName: "ari" },
			pubKeyCredParams: [{ type: "public-key", alg: -7 }],
			excludeCredentials: [{ type: "public-key", id: "BwgJ" }],
		});

		expect(Array.from(new Uint8Array(opts.challenge as ArrayBuffer))).toEqual([
			1, 2, 3,
		]);
		expect(Array.from(new Uint8Array(opts.user.id as ArrayBuffer))).toEqual([
			4, 5, 6,
		]);
		expect(
			Array.from(
				new Uint8Array(opts.excludeCredentials?.[0]?.id as ArrayBuffer),
			),
		).toEqual([7, 8, 9]);
	});

	test("converts JSON request options to ArrayBuffer fields", () => {
		const opts = toRequestOptions({
			challenge: "AQID",
			rpId: "localhost",
			allowCredentials: [{ type: "public-key", id: "BAUG" }],
		});

		expect(Array.from(new Uint8Array(opts.challenge as ArrayBuffer))).toEqual([
			1, 2, 3,
		]);
		expect(
			Array.from(new Uint8Array(opts.allowCredentials?.[0]?.id as ArrayBuffer)),
		).toEqual([4, 5, 6]);
	});
});
