import { afterEach, expect, it, mock, spyOn } from "bun:test";
import { updateList } from "./api";
import { listPatch } from "./listSource";

const originalStorage = Object.getOwnPropertyDescriptor(
	globalThis,
	"localStorage",
);
afterEach(() => {
	mock.restore();
	if (originalStorage)
		Object.defineProperty(globalThis, "localStorage", originalStorage);
	else Reflect.deleteProperty(globalThis, "localStorage");
});

it("sends a rename without replaying cached metadata or any kind of stored source", async () => {
	Object.assign(globalThis, { localStorage: { getItem: () => null } });
	const send = spyOn(globalThis, "fetch");
	for (const [tab, stored, editor] of [
		["manual", "  One.test \r\n\ntwo.test\n", "One.test\ntwo.test"],
		[
			"file",
			"# notes\r\n0.0.0.0 One.test\r\n",
			"# notes\r\n0.0.0.0 One.test\r\n",
		],
		["url", " https://example.com/list ", "https://example.com/list"],
		["url", "http://example.com/legacy", "http://example.com/legacy"],
	] as const) {
		const list = { name: "old", description: "stale", source: stored };
		send.mockResolvedValueOnce(Response.json({}));
		await updateList(42, listPatch(list, "renamed", editor, tab));
		const [path, options] = send.mock.lastCall ?? [];
		expect(path).toBe("/api/lists/42");
		expect(options?.method).toBe("PATCH");
		expect(JSON.parse(String(options?.body))).toEqual({ name: "renamed" });
	}
});

it("retains source edits and the unchanged-URL reimport without sending an unchanged name", () => {
	for (const [tab, stored, edit] of [
		["manual", "old.test\n", "new.test"],
		["file", "# old\n0.0.0.0 old.test", "# new\r\n0.0.0.0 new.test\r\n"],
		["url", "https://example.com/old", "https://example.com/new"],
		["url", " https://example.com/list ", "https://example.com/list"],
	] as const) {
		const patch = listPatch(
			{ source: stored, name: "same" },
			"same",
			edit,
			tab,
		);
		expect(JSON.parse(JSON.stringify(patch))).toEqual({ source: edit });
	}
	const original = { name: "old", source: "# notes\n||old.test^" };
	expect(
		JSON.parse(
			JSON.stringify(listPatch(original, "new", "||new.test^", "file")),
		),
	).toEqual({ name: "new", source: "||new.test^" });
	expect(
		JSON.parse(
			JSON.stringify(listPatch(original, "old", original.source, "file")),
		),
	).toEqual({});
});
