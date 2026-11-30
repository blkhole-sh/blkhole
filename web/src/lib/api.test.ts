import { afterEach, beforeEach, expect, it, mock, spyOn } from "bun:test";
import {
	downloadMobileConfig,
	exportQueryLogs,
	getDevices,
	refreshAuth,
} from "./api";

const user = {
	id: 7,
	twoFactorEnabled: false,
	isAdmin: false,
	name: "User",
	email: "user@example.com",
	timezone: "UTC",
	devices: 0,
	lists: 0,
	schedules: 0,
};
const devices = [
	{
		id: 23,
		hash: "device",
		setupHostname: "device.resolver.example.test",
		name: "Test",
		os: "iOS",
		userId: 7,
		scheduleIds: [],
		scheduleNames: [],
	},
];
const mockFetch = (
	handler: (...args: Parameters<typeof fetch>) => Promise<Response>,
) =>
	spyOn(globalThis, "fetch").mockImplementation(
		Object.assign(handler, { preconnect: fetch.preconnect }),
	);
const saved = new Map<string, string>();
const location = { href: "/dashboard" };

beforeEach(() => {
	saved.set("user", JSON.stringify(user));
	location.href = "/dashboard";
	Object.assign(globalThis, {
		window: { location },
		localStorage: {
			getItem: (key: string) => saved.get(key) ?? null,
			setItem: (key: string, value: string) => saved.set(key, value),
			removeItem: (key: string) => saved.delete(key),
		},
	});
});

afterEach(() => {
	mock.restore();
	for (const name of ["window", "localStorage", "document"])
		Reflect.deleteProperty(globalThis, name);
	saved.clear();
});

it("shares a refresh across 401s, including a stale 401 arriving after the refresh", async () => {
	let refreshes = 0;
	let requests = 0;
	const late = Promise.withResolvers<Response>();
	const refreshed = Promise.withResolvers<Response>();
	mockFetch(async (url) => {
		if (url === "/api/auth/refresh") {
			refreshes++;
			return refreshed.promise;
		}
		requests++;
		if (requests === 3) return late.promise;
		return requests <= 2
			? new Response(null, { status: 401 })
			: Response.json(devices);
	});
	const first = getDevices();
	const second = getDevices();
	const third = getDevices();
	const entryCheck = refreshAuth();
	refreshed.resolve(Response.json({ user }));
	await Promise.all([first, second, entryCheck]);
	late.resolve(new Response(null, { status: 401 }));
	expect(await third).toEqual(devices);
	expect(refreshes).toBe(1);
	expect(requests).toBe(6);
});

for (const status of [401, 403, 503, "offline"]) {
	it(`handles refresh failure (${status}) without caching a failed refresh`, async () => {
		let recover = false;
		mockFetch(async (url) => {
			if (url !== "/api/auth/refresh")
				return new Response(null, { status: 401 });
			if (recover) return Response.json({ user });
			if (typeof status === "number") return new Response(null, { status });
			throw new TypeError("offline");
		});
		await expect(getDevices()).rejects.toThrow();
		const rejected = status === 401 || status === 403;
		expect(localStorage.getItem("user")).toBe(
			rejected ? null : JSON.stringify(user),
		);
		expect(location.href).toBe(rejected ? "/auth/signin" : "/dashboard");
		recover = true;
		expect(await refreshAuth()).toEqual({ user });
	});
}

it("retries CSV and Apple profile downloads with cookies and preserves each file", async () => {
	const files: string[] = [];
	const blobs: Blob[] = [];
	Object.assign(globalThis, {
		document: {
			createElement: () => ({
				download: "",
				click() {
					files.push(this.download);
				},
			}),
		},
	});
	spyOn(URL, "createObjectURL").mockImplementation((blob) => {
		if (!(blob instanceof Blob)) throw new Error("expected Blob download");
		blobs.push(blob);
		return "blob:test";
	});
	const attempts = new Map<string, number>();
	mockFetch(async (input, options) => {
		expect(options?.credentials).toBe("include");
		const path = String(input);
		attempts.set(path, (attempts.get(path) ?? 0) + 1);
		if (path === "/api/auth/refresh") return Response.json({ user });
		return attempts.get(path) === 1
			? new Response(null, { status: 401 })
			: new Response(path);
	});
	await exportQueryLogs([23], "1h");
	await downloadMobileConfig(23);
	expect(attempts.get("/api/auth/refresh")).toBe(2);
	expect(files).toEqual(["query_log_7.csv", "blkhole.mobileconfig"]);
	expect(await Promise.all(blobs.map((blob) => blob.text()))).toEqual([
		"/api/users/7/logs/export?range=1h&deviceIds=23",
		"/api/devices/23/config",
	]);
});
