import { afterEach, beforeEach, expect, it, spyOn } from "bun:test";
import { deleteDevice } from "~/lib/api";
import { createAuthStore } from "./AuthContext";

const original = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
const oldUser = { id: 1, email: "old@example.test" };
const newUser = { id: 2, email: "new@example.test" };
const http: { fetch(path: string, init?: RequestInit): Promise<Response> } =
	globalThis;

beforeEach(() => {
	const values = new Map([["user", JSON.stringify(oldUser)]]);
	Object.defineProperty(globalThis, "localStorage", {
		configurable: true,
		value: {
			getItem: (key: string) => values.get(key) ?? null,
			setItem: (key: string, value: string) => values.set(key, value),
			removeItem: (key: string) => values.delete(key),
		},
	});
});
afterEach(() => {
	if (original) Object.defineProperty(globalThis, "localStorage", original);
	else Reflect.deleteProperty(globalThis, "localStorage");
});

it("doesn't restore an explicitly signed-out user from surviving cookies after an offline logout", async () => {
	using fetch = spyOn(http, "fetch")
		.mockRejectedValueOnce(new TypeError("offline"))
		.mockResolvedValue(Response.json({ user: oldUser }));
	await createAuthStore().logout();
	const nextVisit = createAuthStore();
	await nextVisit.checkAuth();
	expect(fetch).toHaveBeenCalledTimes(1);
	expect(nextVisit.user()).toBeNull();
});

it("keeps the password-only challenge signed out until a second login succeeds", async () => {
	using fetch = spyOn(http, "fetch")
		.mockResolvedValueOnce(Response.json({ requiresTwoFactor: true }))
		.mockResolvedValueOnce(new Response(null, { status: 401 }))
		.mockResolvedValueOnce(Response.json({ user: newUser }));
	const auth = createAuthStore();
	expect(await auth.login(newUser.email, "password")).toBe("requiresTwoFactor");
	expect(auth.isAuthenticated()).toBe(false);
	expect(localStorage.getItem("user")).toBeNull();
	await expect(
		auth.login(newUser.email, "password", "000000"),
	).rejects.toThrow();
	expect(auth.isAuthenticated()).toBe(false);
	expect(await auth.login(newUser.email, "password", "012345")).toBe(
		"authenticated",
	);
	expect(auth.user()?.id).toBe(newUser.id);
	expect(localStorage.getItem("user")).toBe(JSON.stringify(newUser));
	expect(
		fetch.mock.calls.map(([path, init]) => [
			path,
			JSON.parse(String(init?.body)),
			init?.cache,
		]),
	).toEqual(
		[undefined, "000000", "012345"].map((code) => [
			"/api/auth/login",
			{ ...(code && { code }), email: newUser.email, password: "password" },
			"no-store",
		]),
	);
});

for (const method of ["login", "register"] as const) {
	it(`settles an outstanding logout before ${method} sets new cookies`, async () => {
		const gate = Promise.withResolvers<Response>();
		using fetch = spyOn(http, "fetch").mockImplementation(async (path) =>
			path.endsWith("logout") ? gate.promise : Response.json({ user: newUser }),
		);
		const auth = createAuthStore();
		const leaving = auth.logout();
		const entering = auth[method](newUser.email, "test");
		await Promise.resolve();
		const beforeLogoutResponse = fetch.mock.calls.map(([path]) => path);
		gate.resolve(new Response(null, { status: 204 }));
		await Promise.all([leaving, entering]);
		expect(beforeLogoutResponse).toEqual(["/api/auth/logout"]);
		expect(fetch.mock.calls.map(([path]) => path)).toEqual([
			"/api/auth/logout",
			`/api/auth/${method}`,
		]);
		expect(auth.user()?.id).toBe(newUser.id);
		expect(localStorage.getItem("user")).toBe(JSON.stringify(newUser));
	});
}

for (const detected of ["Pacific/Auckland", "", "+05:00"]) {
	it(`registers with ${detected || "an unknown timezone"}, falling back to UTC if needed`, async () => {
		const timezone = detected === "Pacific/Auckland" ? detected : "UTC";
		const options = Intl.DateTimeFormat().resolvedOptions();
		using _zone = spyOn(
			Intl.DateTimeFormat.prototype,
			"resolvedOptions",
		).mockReturnValue({ ...options, timeZone: detected });
		using fetch = spyOn(http, "fetch").mockResolvedValue(
			Response.json({ user: { ...newUser, timezone } }),
		);
		const auth = createAuthStore();
		await auth.register(newUser.email, "test");
		expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({
			email: newUser.email,
			password: "test",
			timezone,
		});
		expect(auth.user()?.timezone).toBe(timezone);
	});
}

it("drains an old refresh before logout without restoring its user", async () => {
	const refresh = Promise.withResolvers<Response>();
	const logout = Promise.withResolvers<Response>();
	using fetch = spyOn(http, "fetch").mockImplementation(async (path) =>
		path.endsWith("refresh") ? refresh.promise : logout.promise,
	);
	const auth = createAuthStore();
	const checking = auth.checkAuth();
	const leaving = auth.logout();
	const beforeRefreshResponse = fetch.mock.calls.map(([path]) => path);
	refresh.resolve(Response.json({ user: oldUser }));
	await checking;
	const afterRefresh = [auth.user(), localStorage.getItem("user")];
	logout.resolve(new Response(null, { status: 204 }));
	await leaving;
	expect(beforeRefreshResponse).toEqual(["/api/auth/refresh"]);
	expect(afterRefresh).toEqual([null, null]);
});

it("never replays an old mutation's late 401 using the new user's cookies", async () => {
	const late = Promise.withResolvers<Response>();
	using fetch = spyOn(http, "fetch")
		.mockReturnValueOnce(late.promise)
		.mockResolvedValueOnce(Response.json({ user: newUser }))
		.mockResolvedValueOnce(Response.json({ user: newUser }))
		.mockResolvedValueOnce(new Response(null, { status: 204 }));
	const deleting = deleteDevice(42);
	await createAuthStore().login(newUser.email, "test");
	late.resolve(new Response(null, { status: 401 }));
	await expect(deleting).rejects.toThrow();
	expect(fetch.mock.calls.map(([path]) => path)).toEqual([
		"/api/devices/42",
		"/api/auth/login",
	]);
});

it("can retry a transient cookie bootstrap error even without a cached user", async () => {
	localStorage.removeItem("user");
	using fetch = spyOn(http, "fetch")
		.mockResolvedValueOnce(new Response(null, { status: 503 }))
		.mockResolvedValueOnce(Response.json({ user: oldUser }));
	const auth = createAuthStore();
	await expect(auth.checkAuth()).rejects.toThrow();
	await auth.checkAuth();
	expect(fetch).toHaveBeenCalledTimes(2);
	expect(auth.user()?.id).toBe(oldUser.id);
});
