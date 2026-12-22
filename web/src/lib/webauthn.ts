// Browser WebAuthn Level 3 helpers converting JSON creation/request options
// from go-webauthn into ArrayBuffer inputs and serializing credentials back.

export interface PublicKeyCredentialDescriptorJSON {
	type: PublicKeyCredentialType;
	id: string;
	transports?: AuthenticatorTransport[];
}

export interface CreationOptionsJSON {
	challenge: string;
	rp: PublicKeyCredentialRpEntity;
	user: {
		id: string;
		name: string;
		displayName: string;
	};
	pubKeyCredParams: PublicKeyCredentialParameters[];
	timeout?: number;
	excludeCredentials?: PublicKeyCredentialDescriptorJSON[];
	authenticatorSelection?: AuthenticatorSelectionCriteria;
	attestation?: AttestationConveyancePreference;
}

export interface RequestOptionsJSON {
	challenge: string;
	timeout?: number;
	rpId?: string;
	allowCredentials?: PublicKeyCredentialDescriptorJSON[];
	userVerification?: UserVerificationRequirement;
}

export interface SerializedAttestationCredential {
	id: string;
	rawId: string;
	type: string;
	response: {
		clientDataJSON: string;
		attestationObject: string;
		transports?: AuthenticatorTransport[];
	};
}

export interface SerializedAssertionCredential {
	id: string;
	rawId: string;
	type: string;
	response: {
		clientDataJSON: string;
		authenticatorData: string;
		signature: string;
		userHandle?: string;
	};
}

/**
 * Decodes an unpadded (or padded) base64url string into an ArrayBuffer.
 */
export function base64URLToBuffer(value: string): ArrayBuffer {
	const normalized = value.replace(/-/g, "+").replace(/_/g, "/");
	const padLen = (4 - (normalized.length % 4)) % 4;
	const binary = atob(normalized + "=".repeat(padLen));
	const bytes = new Uint8Array(binary.length);
	for (let i = 0; i < binary.length; i++) {
		bytes[i] = binary.charCodeAt(i);
	}
	return bytes.buffer;
}

/**
 * Encodes a binary buffer into an unpadded base64url string.
 */
export function bufferToBase64URL(buffer: ArrayBuffer): string {
	const bytes = new Uint8Array(buffer);
	let binary = "";
	for (const byte of bytes) {
		binary += String.fromCharCode(byte);
	}
	return btoa(binary)
		.replace(/\+/g, "-")
		.replace(/\//g, "_")
		.replace(/=+$/g, "");
}

/**
 * Converts JSON creation options from the server into browser WebAuthn options.
 */
export function toCreationOptions(
	json: CreationOptionsJSON,
): PublicKeyCredentialCreationOptions {
	const { excludeCredentials, ...rest } = json;
	return {
		...rest,
		challenge: base64URLToBuffer(json.challenge),
		user: {
			...json.user,
			id: base64URLToBuffer(json.user.id),
		},
		...(excludeCredentials
			? {
					excludeCredentials: excludeCredentials.map((item) => ({
						...item,
						id: base64URLToBuffer(item.id),
					})),
				}
			: {}),
	};
}

/**
 * Converts JSON assertion options from the server into browser WebAuthn options.
 */
export function toRequestOptions(
	json: RequestOptionsJSON,
): PublicKeyCredentialRequestOptions {
	const { allowCredentials, ...rest } = json;
	return {
		...rest,
		challenge: base64URLToBuffer(json.challenge),
		...(allowCredentials
			? {
					allowCredentials: allowCredentials.map((item) => ({
						...item,
						id: base64URLToBuffer(item.id),
					})),
				}
			: {}),
	};
}

/**
 * Prompts the browser authenticator to create a new Passkey credential and
 * serializes the attestation response for go-webauthn verification.
 */
export async function createPasskeyCredential(
	options: CreationOptionsJSON,
): Promise<SerializedAttestationCredential> {
	if (!navigator.credentials?.create) {
		throw new Error("Passkeys are not supported in this browser.");
	}
	const cred = await navigator.credentials.create({
		publicKey: toCreationOptions(options),
	});
	if (!(cred instanceof PublicKeyCredential)) {
		throw new Error("Passkey registration was cancelled.");
	}
	const response = cred.response as AuthenticatorAttestationResponse;
	const transports =
		typeof response.getTransports === "function"
			? (response.getTransports() as AuthenticatorTransport[])
			: undefined;

	return {
		id: cred.id,
		rawId: bufferToBase64URL(cred.rawId),
		type: cred.type,
		response: {
			clientDataJSON: bufferToBase64URL(response.clientDataJSON),
			attestationObject: bufferToBase64URL(response.attestationObject),
			...(transports && transports.length > 0 ? { transports } : {}),
		},
	};
}

/**
 * Prompts the browser authenticator for a Passkey assertion and serializes the
 * response for go-webauthn verification.
 */
export async function getPasskeyAssertion(
	options: RequestOptionsJSON,
): Promise<SerializedAssertionCredential> {
	if (!navigator.credentials?.get) {
		throw new Error("Passkeys are not supported in this browser.");
	}
	const cred = await navigator.credentials.get({
		publicKey: toRequestOptions(options),
	});
	if (!(cred instanceof PublicKeyCredential)) {
		throw new Error("Passkey verification was cancelled.");
	}
	const response = cred.response as AuthenticatorAssertionResponse;

	return {
		id: cred.id,
		rawId: bufferToBase64URL(cred.rawId),
		type: cred.type,
		response: {
			clientDataJSON: bufferToBase64URL(response.clientDataJSON),
			authenticatorData: bufferToBase64URL(response.authenticatorData),
			signature: bufferToBase64URL(response.signature),
			...(response.userHandle
				? { userHandle: bufferToBase64URL(response.userHandle) }
				: {}),
		},
	};
}
