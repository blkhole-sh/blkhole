export function browserTimezone(): string {
	try {
		const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
		// Browsers can also report an offset, which isn't an IANA location.
		return zone && !/^[+-]/.test(zone) ? zone : "UTC";
	} catch {
		return "UTC";
	}
}
