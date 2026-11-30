import type { List } from "./model";
import { domain } from "./validate";

const validateDomain = domain();

const manualLines = (source: string) =>
	source
		.split(/\r?\n/)
		.map((line) => line.trim())
		.filter(Boolean);

export function listPatch(
	list: Pick<List, "name" | "source">,
	name: string,
	source: string,
	tab: ReturnType<typeof classifyListSource>["tab"],
) {
	const patch: Partial<Pick<List, "name" | "source">> = {};
	if (name !== list.name) patch.name = name;
	let original = list.source;
	if (tab === "manual" && source !== original)
		original = manualLines(original).join("\n");
	if (tab === "url") original = original.trim();
	// Confirming an unchanged URL explicitly refreshes it; a rename must not.
	if (source !== original || (tab === "url" && name === list.name))
		patch.source = source;
	return patch;
}

// The API stores the source, but not the original upload type or filename.
export function classifyListSource(source: string) {
	if (/^https?:\/\/\S+$/i.test(source.trim())) return { tab: "url" } as const;
	const domains = manualLines(source);
	if (domains.every((line) => !validateDomain(line))) {
		return { tab: "manual", domains } as const;
	}
	return { tab: "file" } as const;
}
