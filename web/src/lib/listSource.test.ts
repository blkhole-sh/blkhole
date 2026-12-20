import { describe, expect, it } from "bun:test";
import { classifyListSource } from "./listSource";

describe("editing a stored list source", () => {
	it("shows only plain hostnames in manual entry", () => {
		expect(classifyListSource(" one.test \r\n\ntwo.test\n")).toEqual({
			tab: "manual",
			domains: ["one.test", "two.test"],
		});
	});

	it.each([
		"# comment\n0.0.0.0 ads.test\n",
		"||ads.test^\n@@||allow.test^",
		"one.test\n# note",
	])("preserves formatted file content: %s", (source) => {
		expect(classifyListSource(source)).toEqual({ tab: "file" });
	});

	it.each(["https://example.com/list", "http://example.com/legacy"])(
		"opens %s in the URL editor",
		(source) => {
			expect(classifyListSource(source)).toEqual({ tab: "url" });
		},
	);
});
