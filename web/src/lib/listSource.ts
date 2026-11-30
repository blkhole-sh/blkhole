import { domain } from "./validate";

const validateDomain = domain();

// The API stores the source, but not the original upload type or filename.
export function classifyListSource(source: string) {
	if (/^https?:\/\/\S+$/i.test(source.trim())) return { tab: "url" } as const;
	const domains = source
		.split(/\r?\n/)
		.map((line) => line.trim())
		.filter(Boolean);
	if (domains.every((line) => !validateDomain(line))) {
		return { tab: "manual", domains } as const;
	}
	return { tab: "file" } as const;
}
