/** Returns an error if the value is empty or whitespace-only. */
export const required =
	(msg = "Required") =>
	(v: string): string | undefined =>
		!v.trim() ? msg : undefined;

/** Returns an error if the value is a non-empty string that isn't a valid email address. */
export const email =
	(msg = "Invalid email") =>
	(v: string): string | undefined =>
		v.trim() && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(v.trim()) ? msg : undefined;

/** Returns an error if the value is shorter than `n` characters. */
export const minLength =
	(n: number, msg?: string) =>
	(v: string): string | undefined =>
		v.length < n ? (msg ?? `At least ${n} characters`) : undefined;

/** Blocklist downloads require an absolute HTTPS URL. */
export const url =
	(msg = "Enter a valid HTTPS URL") =>
	(v: string): string | undefined => {
		const value = v.trim();
		if (!value) return undefined;
		if (!/^https:\/\/[^/@?#\\\s]+(?:[/?#][^\\\s]*)?$/i.test(value)) return msg;
		try {
			return new URL(value).hostname ? undefined : msg;
		} catch {
			return msg;
		}
	};

/** Returns an error if the value isn't a valid DNS hostname. */
export const domain =
	(msg = "Invalid domain") =>
	(v: string): string | undefined => {
		const value = v.trim();
		if (!value || value.length > 253) return msg;
		const labels = value.split(".");
		if (labels.length < 2) return msg;
		return labels.every(
			(label) =>
				label.length > 0 &&
				label.length <= 63 &&
				/^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/i.test(label),
		)
			? undefined
			: msg;
	};

/** Accept a concrete IPv4 or bracketed IPv6 address and a numeric port. */
export const upstreamDNS = (value: string): string | undefined => {
	const match = /^(\[[\da-f:.]+\]|(?:\d+\.){3}\d+):(\d+)$/i.exec(value.trim());
	const host = match?.[1];
	const port = Number(match?.[2]);
	if (!host || port < 1 || port > 65535) return "Use IP:port";
	try {
		const ip = new URL(`http://${host}`).hostname;
		// URL normalizes IPv6; IPv4 must already be in dotted decimal (not octal).
		if (
			(!host.startsWith("[") && host !== ip) ||
			ip === "0.0.0.0" ||
			ip === "[::]" ||
			ip === "[::ffff:0:0]"
		)
			return "Use IP:port";
	} catch {
		return "Use IP:port";
	}
};

/** Schedule windows use 5-minute slots in HH:MM format. */
export const scheduleTime = (value: string): string | undefined =>
	/^(?:[01]\d|2[0-3]):[0-5][05]$/.test(value)
		? undefined
		: "Enter a time in 5-minute increments";

/** Runs validators left-to-right and returns the first error message, or undefined if all pass. */
export const compose =
	(...validators: ((v: string) => string | undefined)[]) =>
	(v: string): string | undefined =>
		validators.reduce<string | undefined>((err, fn) => err ?? fn(v), undefined);
