export const cx = (...classes: (string | undefined | null | false)[]) => {
	return classes.filter(Boolean).join(" ");
};

export const isIOS = (os: string) => os === "iOS";
export const isMacOS = (os: string) => os === "macOS";
export const isAndroid = (os: string) => os === "Android";
export const isLinux = (os: string) => os === "Linux";
export const isWindows = (os: string) => os === "Windows";
export const isApple = (os: string) => isIOS(os) || isMacOS(os);

export const formatTime = (t: string) => {
	const [hours, minutes] = t.split(":");
	// A schedule time is a wall-clock value, not an instant on today's DST timeline.
	const d = new Date(Date.UTC(2000, 0, 1, Number(hours), Number(minutes)));
	return d.toLocaleTimeString([], {
		timeZone: "UTC",
		hour: "numeric",
		minute: "2-digit",
	});
};

export const isAllDay = (start: string, end: string) => start === end;
