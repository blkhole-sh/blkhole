import { afterEach, beforeEach, expect, it, spyOn } from "bun:test";
import { deleteAccountAndLogout } from "~/components/modal/DeleteAccountModal";
import { createAuthStore } from "~/context/AuthContext";
import { createList, deleteList, updateList } from "./api";
import { dnsRefreshPending, setDnsRefreshPending } from "./dnsRefreshNotice";

const http: { fetch(url: string, init?: RequestInit): Promise<Response> } =
	globalThis;
const storage = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
const user = { id: 7, email: "private@example.org" };
const dto = { id: 4, name: "private list", source: "private.example" };
const accepted = () =>
	Response.json({ ...dto, message: "DNS refresh pending" }, { status: 202 });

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
	setDnsRefreshPending(false);
	if (storage) Object.defineProperty(globalThis, "localStorage", storage);
	else Reflect.deleteProperty(globalThis, "localStorage");
});

it("preserves the saved list DTO and signals pending DNS without retrying any mutation", async () => {
	using fetch = spyOn(http, "fetch").mockImplementation(async () => accepted());
	expect(await createList(dto.name, "", dto.source)).toMatchObject(dto);
	expect(dnsRefreshPending()).toBe(true);
	setDnsRefreshPending(false);
	expect(await updateList(dto.id, { name: dto.name })).toMatchObject(dto);
	expect(dnsRefreshPending()).toBe(true);
	setDnsRefreshPending(false);
	await deleteList(dto.id);
	expect(dnsRefreshPending()).toBe(true);
	expect(fetch).toHaveBeenCalledTimes(3);
});

it("keeps the notice but no user data after an accepted account deletion", async () => {
	using fetch = spyOn(http, "fetch")
		.mockResolvedValueOnce(accepted())
		.mockResolvedValueOnce(new Response(null, { status: 204 }));
	const auth = createAuthStore();
	await deleteAccountAndLogout(auth);
	expect(fetch).toHaveBeenCalledTimes(2);
	expect(auth.isAuthenticated()).toBe(false);
	expect(localStorage.getItem("user")).toBeNull();
	expect(dnsRefreshPending()).toBe(true);
});

it("does not show the notice for normal success or a rejected mutation", async () => {
	using fetch = spyOn(http, "fetch")
		.mockResolvedValueOnce(Response.json(dto))
		.mockResolvedValueOnce(new Response(null, { status: 204 }))
		.mockResolvedValueOnce(new Response(null, { status: 500 }));
	await createList(dto.name, "", dto.source);
	await deleteList(dto.id);
	await expect(deleteList(dto.id)).rejects.toThrow();
	expect(dnsRefreshPending()).toBe(false);
	expect(fetch).toHaveBeenCalledTimes(3);
});
