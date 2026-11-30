import { describe, expect, it } from "bun:test";
import {
	validateEmail,
	validateNewPassword,
	validatePassword,
} from "./authFields";

describe("auth form fields", () => {
	it("requires a complete email address for sign-in and registration", () => {
		for (const value of ["  ", "user", "user@example", "a@@example.org"]) {
			expect(validateEmail(value)).toBeTruthy();
		}
		expect(validateEmail(" User@example.org ")).toBeUndefined();
	});

	it("rejects blank passwords even when they meet the minimum length", () => {
		for (const validate of [validatePassword, validateNewPassword]) {
			expect(validate(" ".repeat(12))).toBe("Required");
		}
	});

	it("enforces the minimum length only for new passwords", () => {
		expect(validatePassword("legacy")).toBeUndefined();
		expect(validateNewPassword("short")).toBe("At least 12 characters");
		expect(validateNewPassword(" twelve chars ")).toBeUndefined();
	});
});
