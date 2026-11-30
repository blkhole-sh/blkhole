import { afterEach, beforeEach, expect, it, spyOn } from "bun:test";
import { createAuthStore } from "~/context/AuthContext";
import { deleteAccountAndLogout } from "./DeleteAccountModal";

const user = {
	id: 1,
	twoFactorEnabled: false,
	isAdmin: true,
	name: "A",
	email: "a@example.org",
	timezone: "UTC",
	devices: 0,
	lists: 0,
	schedules: 0,
};
const http: { fetch(url: string, init?: RequestInit): Promise<Response> } =
	globalThis;
const originalStorage = Object.getOwnPropertyDescriptor(
	globalThis,
	"localStorage",
);

beforeEach(() => {
	const items = new Map([["user", JSON.stringify(user)]]);
	Object.defineProperty(globalThis, "localStorage", {
		configurable: true,
		value: {
			getItem: (key: string) => items.get(key) ?? null,
			setItem: (key: string, value: string) => items.set(key, value),
			removeItem: (key: string) => items.delete(key),
		},
	});
});

afterEach(() => {
	if (originalStorage)
		Object.defineProperty(globalThis, "localStorage", originalStorage);
	else Reflect.deleteProperty(globalThis, "localStorage");
});

it("clears both auth stores after deletion, before the logout response", async () => {
	const auth = createAuthStore();
	const logoutStarted = Promise.withResolvers<void>();
	const logoutResponse = Promise.withResolvers<Response>();
	using fetch = spyOn(http, "fetch")
		.mockResolvedValueOnce(new Response(null, { status: 204 }))
		.mockImplementationOnce(() => {
			logoutStarted.resolve();
			return logoutResponse.promise;
		});

	expect(auth.isAuthenticated()).toBe(true);
	const deletion = deleteAccountAndLogout(auth);
	await logoutStarted.promise;
	expect(fetch).toHaveBeenNthCalledWith(
		1,
		"/api/users/1",
		expect.objectContaining({ method: "DELETE" }),
	);
	expect(fetch).toHaveBeenNthCalledWith(
		2,
		"/api/auth/logout",
		expect.objectContaining({ method: "POST" }),
	);
	expect(auth.user()).toBeNull();
	expect(auth.isAuthenticated()).toBe(false);
	expect(localStorage.getItem("user")).toBeNull();
	logoutResponse.resolve(new Response(null, { status: 204 }));
	await deletion;
});

it("keeps the cached and in-memory user if deletion fails", async () => {
	const auth = createAuthStore();
	using fetch = spyOn(http, "fetch").mockResolvedValue(
		new Response(null, { status: 500 }),
	);

	await expect(deleteAccountAndLogout(auth)).rejects.toThrow();
	expect(fetch).toHaveBeenCalledTimes(1);
	expect(auth.isAuthenticated()).toBe(true);
	expect(auth.user()).toEqual(user);
	expect(localStorage.getItem("user")).toBe(JSON.stringify(user));
});
