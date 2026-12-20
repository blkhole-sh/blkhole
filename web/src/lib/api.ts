/**
 * API client for authenticated requests to the blkhole server backend
 */
import { setDnsRefreshPending } from "./dnsRefreshNotice";
import type {
	Device,
	List,
	QueryLogPage,
	QueryStats,
	Quote,
	Schedule,
	Settings,
	User,
} from "./model";

const API_BASE = "/api";

const SIGNED_OUT = "blkhole:signed-out";
export const isSignedOut = () => localStorage.getItem(SIGNED_OUT) !== null;

export class APIError extends Error {
	constructor(readonly status: number) {
		super(`API Error: ${status}`);
	}
}

export class RefreshRejected extends Error {}
export class SessionChanged extends Error {}

let identity = 0;
let identityChange: Promise<unknown> | undefined;
let refreshInFlight: Promise<{ user: User }> | undefined;
let refreshGeneration = 0;

function requireIdentity(expected: number) {
	if (identity !== expected) throw new SessionChanged("Session changed");
}

// Set-Cookie is applied by the browser before JS sees the response. Drain any
// earlier cookie writer, even on failure, before sending the next identity change.
function changeIdentity<T>(
	action: (current: number) => Promise<T>,
): Promise<T> {
	const current = ++identity;
	const previous = identityChange ?? refreshInFlight;
	const run = () => action(current);
	const pending = (previous ? previous.then(run, run) : run()).finally(() => {
		if (identityChange === pending) identityChange = undefined;
	});
	identityChange = pending;
	return pending;
}

const authenticate = (
	endpoint: "login" | "register",
	email: string,
	password: string,
	extra: { timezone: string } | { code: string | undefined },
) =>
	changeIdentity(async (current) => {
		const response = await fetch(`${API_BASE}/auth/${endpoint}`, {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({ email, password, ...extra }),
			cache: "no-store",
			credentials: "include",
		});
		if (!response.ok) {
			if (endpoint === "login") throw new APIError(response.status);
			throw new Error(await response.text());
		}
		const {
			user,
			requiresTwoFactor,
		}: { user?: User; requiresTwoFactor?: boolean } = await response.json();
		requireIdentity(current);
		if (endpoint === "login" && requiresTwoFactor === true) {
			localStorage.setItem(SIGNED_OUT, "1");
			localStorage.removeItem("user");
			return { requiresTwoFactor: true as const };
		}
		if (!user) throw new Error("Missing authenticated user");
		localStorage.setItem("user", JSON.stringify(user));
		localStorage.removeItem(SIGNED_OUT);
		return { user };
	});

export const login = (email: string, password: string, code?: string) =>
	authenticate("login", email, password, { code });
export const register = (email: string, password: string, timezone: string) =>
	authenticate("register", email, password, { timezone });

export const logout = () => {
	// HttpOnly cookies can survive a failed POST. Only a new, explicit login or
	// registration is allowed to restore the session after a local sign-out.
	localStorage.setItem(SIGNED_OUT, "1");
	localStorage.removeItem("user");
	return changeIdentity(async () => {
		try {
			const response = await fetch(`${API_BASE}/auth/logout`, {
				method: "POST",
				credentials: "include",
			});
			if (!response.ok) throw new Error(`HTTP ${response.status}`);
		} catch (error) {
			console.warn("Logout endpoint failed:", error);
		}
	});
};

const requestRefresh = async (current: number): Promise<{ user: User }> => {
	const response = await fetch(`${API_BASE}/auth/refresh`, {
		method: "POST",
		credentials: "include",
	});
	requireActiveSession(current);
	if (response.status === 401 || response.status === 403) {
		localStorage.removeItem("user");
		throw new RefreshRejected("Authentication failed");
	}
	if (!response.ok) throw new Error(`Token refresh failed: ${response.status}`);
	const { user } = await response.json();
	requireActiveSession(current);
	localStorage.setItem("user", JSON.stringify(user));
	refreshGeneration++;
	return { user };
};

function requireActiveSession(current: number) {
	requireIdentity(current);
	if (isSignedOut()) throw new RefreshRejected("Signed out");
	if (identityChange) throw new SessionChanged("Session changing");
}

export const refreshAuth = async () => {
	const current = identity;
	requireActiveSession(current);
	refreshInFlight ??= requestRefresh(current).finally(() => {
		refreshInFlight = undefined;
	});
	try {
		return await refreshInFlight;
	} catch (error) {
		requireIdentity(current);
		throw error;
	}
};

const authenticatedFetch = async (endpoint: string, options?: RequestInit) => {
	const current = identity;
	const generation = refreshGeneration;
	const request = () =>
		fetch(`${API_BASE}${endpoint}`, { ...options, credentials: "include" });
	requireActiveSession(current);
	let response = await request();
	requireActiveSession(current);
	if (response.status === 401) {
		// Another request may already have refreshed while this 401 was in transit.
		if (generation === refreshGeneration) {
			try {
				await refreshAuth();
			} catch (error) {
				requireIdentity(current);
				if (error instanceof RefreshRejected)
					window.location.href = "/auth/signin";
				throw error;
			}
		}
		requireActiveSession(current);
		response = await request();
		requireActiveSession(current);
	}
	if (!response.ok) throw new APIError(response.status);
	return response;
};

const api = async <T>(endpoint: string, options?: RequestInit): Promise<T> => {
	const response = await authenticatedFetch(endpoint, {
		headers: { "Content-Type": "application/json" },
		...options,
	});
	if (
		response.status === 202 &&
		((options?.method === "PUT" && endpoint === "/lists") ||
			((options?.method === "PATCH" || options?.method === "DELETE") &&
				/^\/(lists|users)\/\d+$/.test(endpoint)))
	) {
		setDnsRefreshPending(true);
	}
	return response.status === 204 ? (undefined as T) : response.json();
};

/**
 * Get current user data from localStorage
 * @returns Parsed user object
 * @throws Error if user data is missing or invalid
 */
const getCurrentUser = (): User => {
	const userData = localStorage.getItem("user");
	if (!userData) throw new Error("No user data");
	try {
		return JSON.parse(userData);
	} catch {
		throw new Error("Invalid user data");
	}
};

// API endpoints for different resources

/** The block page is public; quote failures must not trigger an auth redirect. */
export const getQuote = async (): Promise<Quote> => {
	const response = await fetch(`${API_BASE}/quote`);
	if (!response.ok)
		throw new Error(`Failed to fetch quote: ${response.status}`);
	return response.json();
};

/** Get all devices for the current user - returns DeviceDTO with schedule counts */
export const getDevices = (): Promise<Device[]> => {
	const user = getCurrentUser();
	return api(`/users/${user.id}/devices`);
};

/** Get all domain lists for the current user - returns ListDTO with rule and schedule counts */
export const getLists = (): Promise<List[]> => {
	const user = getCurrentUser();
	return api(`/users/${user.id}/lists`);
};

/** Get all schedules for the current user - returns ScheduleDTO with device, domain, and list counts */
export const getSchedules = (effectiveOnly = false): Promise<Schedule[]> => {
	const user = getCurrentUser();
	return api(
		`/users/${user.id}/schedules${effectiveOnly ? "?effective=true" : ""}`,
	);
};

/** Create a new device for the current user */
export const createDevice = (name: string, os: string): Promise<Device> => {
	const user = getCurrentUser();
	return api("/devices", {
		method: "PUT",
		body: JSON.stringify({ name, os, userId: user.id }),
	});
};

/** Update a device by ID */
export const updateDevice = (
	id: number,
	name: string,
	os: string,
): Promise<Device> =>
	api(`/devices/${id}`, {
		method: "PATCH",
		body: JSON.stringify({ name, os }),
	});

/** Delete a device by ID */
export const deleteDevice = (id: number): Promise<void> =>
	api(`/devices/${id}`, { method: "DELETE" });

/** Update a blocklist by ID */
export const updateList = (
	id: number,
	{ name, source }: Partial<Pick<List, "name" | "source">>,
): Promise<List> =>
	api(`/lists/${id}`, {
		method: "PATCH",
		body: JSON.stringify({ name, source }),
	});

/** Delete a blocklist by ID */
export const deleteList = (id: number): Promise<void> =>
	api(`/lists/${id}`, { method: "DELETE" });

/** Update a schedule by ID */
export const updateSchedule = (
	id: number,
	name: string,
	startTime: string,
	endTime: string,
	active: boolean,
	days: {
		monday: boolean;
		tuesday: boolean;
		wednesday: boolean;
		thursday: boolean;
		friday: boolean;
		saturday: boolean;
		sunday: boolean;
	},
	listIds: number[],
	deviceIds: number[],
): Promise<Schedule> =>
	api(`/schedules/${id}`, {
		method: "PATCH",
		body: JSON.stringify({
			name,
			startTime,
			endTime,
			active,
			listIds,
			deviceIds,
			...days,
		}),
	});

/** Delete a schedule by ID */
export const deleteSchedule = (id: number): Promise<void> =>
	api(`/schedules/${id}`, { method: "DELETE" });

/** Create a new blocklist for the current user */
export const createList = (
	name: string,
	description: string,
	source: string,
): Promise<List> => {
	const user = getCurrentUser();
	return api("/lists", {
		method: "PUT",
		body: JSON.stringify({ name, description, source, userId: user.id }),
	});
};

/** Create a new schedule for the current user */
export const createSchedule = (
	name: string,
	startTime: string,
	endTime: string,
	days: {
		monday: boolean;
		tuesday: boolean;
		wednesday: boolean;
		thursday: boolean;
		friday: boolean;
		saturday: boolean;
		sunday: boolean;
	},
	listIds: number[],
	deviceIds: number[],
): Promise<Schedule> => {
	const user = getCurrentUser();
	return api("/schedules", {
		method: "PUT",
		body: JSON.stringify({
			name,
			startTime,
			endTime,
			active: true,
			userId: user.id,
			listIds,
			deviceIds,
			...days,
		}),
	});
};

/** Get query statistics for the current user - returns total and blocked query counts over time */
export const getQueryStats = (
	range: "24h" | "7d" | "30d" = "24h",
	deviceId?: number,
): Promise<QueryStats> => {
	const user = getCurrentUser();
	const params = new URLSearchParams({ range });
	if (deviceId) params.set("deviceId", String(deviceId));
	return api(`/users/${user.id}/stats/queries?${params}`);
};

export const getQueryLogs = (options: {
	range: "1h" | "24h" | "7d" | "30d";
	deviceId?: number;
	limit?: number;
	offset?: number;
}): Promise<QueryLogPage> => {
	const user = getCurrentUser();
	const params = new URLSearchParams({
		range: options.range,
		limit: String(options.limit ?? 8),
		offset: String(options.offset ?? 0),
	});
	if (options.deviceId) params.set("deviceId", String(options.deviceId));
	return api(`/users/${user.id}/logs?${params}`);
};

export const exportQueryLogs = async (
	deviceIds: number[],
	range: "1h" | "24h" | "7d" | "30d",
) => {
	const user = getCurrentUser();
	const params = new URLSearchParams({ range });
	if (deviceIds.length > 0) params.set("deviceIds", deviceIds.join(","));
	return download(
		`/users/${user.id}/logs/export?${params}`,
		`query_log_${user.id}.csv`,
	);
};

export const downloadMobileConfig = (deviceId: number) =>
	download(`/devices/${deviceId}/config`, "blkhole.mobileconfig");

export const isRootCAAvailable = async (): Promise<boolean> => {
	try {
		const response = await fetch(`${API_BASE}/ca.cer`, {
			method: "HEAD",
			cache: "no-store",
		});
		return response.ok;
	} catch {
		return false;
	}
};

const download = async (endpoint: string, filename: string) => {
	const response = await authenticatedFetch(endpoint);
	const blobUrl = URL.createObjectURL(await response.blob());
	const link = document.createElement("a");
	link.href = blobUrl;
	link.download = filename;
	link.click();
	URL.revokeObjectURL(blobUrl);
};

/** Read the instance administrator's DNS settings with the current session. */
export const getSettings = (): Promise<Settings> => api("/settings");

/** Save only the account fields the current user edited. */
export const updateAccount = (
	changes: Partial<Pick<User, "email" | "timezone">>,
): Promise<User> =>
	api(`/users/${getCurrentUser().id}`, {
		method: "PATCH",
		body: JSON.stringify(changes),
	});

/** Persist and immediately apply editable server settings. */
export const updateSettings = (upstreamDns: string): Promise<Settings> =>
	api("/settings", {
		method: "PATCH",
		body: JSON.stringify({ upstreamDns }),
	});

/**
 * Change the current user's password
 * @param currentPassword - The user's current password for verification
 * @param newPassword - The new password to set
 */
export const changePassword = (
	currentPassword: string,
	newPassword: string,
): Promise<void> => {
	const user = getCurrentUser();
	return api(`/users/${user.id}`, {
		method: "PATCH",
		body: JSON.stringify({ currentPassword, newPassword }),
	});
};

/** Delete the current user's account */
export const deleteAccount = (): Promise<void> => {
	const user = getCurrentUser();
	return api(`/users/${user.id}`, { method: "DELETE" });
};

export const startTwoFactor = (password: string) =>
	api<{ secret: string }>("/auth/2fa/setup", {
		method: "POST",
		cache: "no-store",
		body: JSON.stringify({ password }),
	});

export const confirmTwoFactor = (code: string) =>
	api<{ recoveryCodes: string[] }>("/auth/2fa/confirm", {
		method: "POST",
		cache: "no-store",
		body: JSON.stringify({ code }),
	});

export const disableTwoFactor = (password: string, code: string) =>
	api<void>("/auth/2fa/disable", {
		method: "POST",
		cache: "no-store",
		body: JSON.stringify({ password, code }),
	});
