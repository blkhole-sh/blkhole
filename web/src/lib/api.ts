import type {
	CreationOptionsJSON,
	RequestOptionsJSON,
	SerializedAssertionCredential,
	SerializedAttestationCredential,
} from "./webauthn";

export interface Quote {
	quote: string;
	author: string;
}

export type InviteMode = "open" | "named" | "recovery";

export interface InviteInfo {
	mode: InviteMode;
	username?: string;
	domain?: string;
}

export interface CreationCeremonyBegin {
	challenge_id: string;
	publicKey: CreationOptionsJSON;
}

export interface AssertionCeremonyBegin {
	challenge_id: string;
	publicKey: RequestOptionsJSON;
}

export interface InviteFinishResult {
	username: string;
	mcp_url: string;
	mcp_token: string;
}

export interface PasskeyItem {
	id: string;
	name: string;
}

export interface DeviceItem {
	name: string;
	os: string;
}

export interface MeResponse {
	username: string;
	mcp_url: string;
	passkeys: PasskeyItem[];
	devices: DeviceItem[];
	logging: boolean;
}

export interface RegenerateMCPResult {
	mcp_url: string;
	mcp_token: string;
}

export class ApiError extends Error {
	readonly status: number;

	constructor(status: number, message: string) {
		super(message);
		this.name = "ApiError";
		this.status = status;
	}
}

async function requestJSON<T>(
	path: string,
	init: RequestInit = {},
): Promise<T> {
	const headers = new Headers(init.headers);
	if (init.body !== undefined && !headers.has("Content-Type")) {
		headers.set("Content-Type", "application/json");
	}
	const res = await fetch(path, {
		credentials: "include",
		...init,
		headers,
	});
	const text = await res.text();
	let parsed: unknown;
	if (text) {
		try {
			parsed = JSON.parse(text);
		} catch {
			parsed = undefined;
		}
	}
	if (!res.ok) {
		const message =
			typeof parsed === "object" &&
			parsed !== null &&
			"error" in parsed &&
			typeof (parsed as { error: unknown }).error === "string"
				? (parsed as { error: string }).error
				: res.statusText || "Request failed";
		throw new ApiError(res.status, message);
	}
	return parsed as T;
}

export function getQuote(): Promise<Quote> {
	return requestJSON<Quote>("/api/quote");
}

export function getInvite(hash: string): Promise<InviteInfo> {
	return requestJSON<InviteInfo>(`/api/invites/${encodeURIComponent(hash)}`);
}

export function beginInvite(
	hash: string,
	username?: string,
): Promise<CreationCeremonyBegin> {
	return requestJSON<CreationCeremonyBegin>(
		`/api/invites/${encodeURIComponent(hash)}/begin`,
		{
			method: "POST",
			body: JSON.stringify(username ? { username } : {}),
		},
	);
}

export function finishInvite(
	hash: string,
	challengeId: string,
	credential: SerializedAttestationCredential,
	name?: string,
): Promise<InviteFinishResult> {
	return requestJSON<InviteFinishResult>(
		`/api/invites/${encodeURIComponent(hash)}/finish`,
		{
			method: "POST",
			body: JSON.stringify({
				challenge_id: challengeId,
				credential,
				...(name ? { name } : {}),
			}),
		},
	);
}

export function checkLoginUser(
	username: string,
): Promise<{ username: string }> {
	return requestJSON<{ username: string }>(
		`/api/login/${encodeURIComponent(username)}`,
	);
}

export function beginLogin(username: string): Promise<AssertionCeremonyBegin> {
	return requestJSON<AssertionCeremonyBegin>(
		`/api/login/${encodeURIComponent(username)}/begin`,
		{ method: "POST" },
	);
}

export function finishLogin(
	username: string,
	challengeId: string,
	credential: SerializedAssertionCredential,
): Promise<{ username: string }> {
	return requestJSON<{ username: string }>(
		`/api/login/${encodeURIComponent(username)}/finish`,
		{
			method: "POST",
			body: JSON.stringify({ challenge_id: challengeId, credential }),
		},
	);
}

export function getMe(): Promise<MeResponse> {
	return requestJSON<MeResponse>("/api/me");
}

export function logout(): Promise<{ ok: boolean }> {
	return requestJSON<{ ok: boolean }>("/api/logout", { method: "POST" });
}

export function regenerateMCPToken(): Promise<RegenerateMCPResult> {
	return requestJSON<RegenerateMCPResult>("/api/mcp/regenerate", {
		method: "POST",
	});
}

export function beginAddPasskey(): Promise<CreationCeremonyBegin> {
	return requestJSON<CreationCeremonyBegin>("/api/passkeys/begin", {
		method: "POST",
	});
}

export function finishAddPasskey(
	challengeId: string,
	credential: SerializedAttestationCredential,
	name?: string,
): Promise<{ passkey: PasskeyItem }> {
	return requestJSON<{ passkey: PasskeyItem }>("/api/passkeys/finish", {
		method: "POST",
		body: JSON.stringify({
			challenge_id: challengeId,
			credential,
			...(name ? { name } : {}),
		}),
	});
}

export function deletePasskey(id: string): Promise<{ deleted: boolean }> {
	return requestJSON<{ deleted: boolean }>(
		`/api/passkeys/${encodeURIComponent(id)}`,
		{ method: "DELETE" },
	);
}

export function deleteDevice(name: string): Promise<{ deleted: boolean }> {
	return requestJSON<{ deleted: boolean }>(
		`/api/devices/${encodeURIComponent(name)}`,
		{ method: "DELETE" },
	);
}

export function setLogging(enabled: boolean): Promise<{ logging: boolean }> {
	return requestJSON<{ logging: boolean }>("/api/logging", {
		method: "PUT",
		body: JSON.stringify({ enabled }),
	});
}

export function deleteLogs(): Promise<{ deleted: boolean }> {
	return requestJSON<{ deleted: boolean }>("/api/logs", { method: "DELETE" });
}

export function beginDeleteAccount(): Promise<AssertionCeremonyBegin> {
	return requestJSON<AssertionCeremonyBegin>("/api/account/delete/begin", {
		method: "POST",
	});
}

export function finishDeleteAccount(
	challengeId: string,
	credential: SerializedAssertionCredential,
): Promise<{ deleted: boolean }> {
	return requestJSON<{ deleted: boolean }>("/api/account/delete/finish", {
		method: "POST",
		body: JSON.stringify({ challenge_id: challengeId, credential }),
	});
}
