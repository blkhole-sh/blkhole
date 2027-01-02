// @ts-check

/**
 * Decode an unpadded or padded base64url string into an ArrayBuffer.
 * @param {string} value
 * @returns {ArrayBuffer}
 */
function base64urlToBuffer(value) {
	const base64 = value.replace(/-/g, "+").replace(/_/g, "/");
	const padded = base64 + "=".repeat((4 - (base64.length % 4)) % 4);
	const binary = atob(padded);
	const bytes = new Uint8Array(binary.length);
	for (let i = 0; i < binary.length; i++) {
		bytes[i] = binary.charCodeAt(i);
	}
	return bytes.buffer;
}

/**
 * Encode an ArrayBuffer or view into an unpadded base64url string.
 * @param {ArrayBuffer | ArrayBufferView} input
 * @returns {string}
 */
function bufferToBase64url(input) {
	const bytes =
		input instanceof ArrayBuffer
			? new Uint8Array(input)
			: new Uint8Array(input.buffer, input.byteOffset, input.byteLength);
	let binary = "";
	for (let i = 0; i < bytes.length; i++) {
		binary += String.fromCharCode(bytes[i]);
	}
	return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

/**
 * Convert JSON credential creation options from the server into WebAuthn API types.
 * @param {Record<string, any>} raw
 * @returns {PublicKeyCredentialCreationOptions}
 */
function parseCreationOptions(raw) {
	return /** @type {PublicKeyCredentialCreationOptions} */ ({
		...raw,
		challenge: base64urlToBuffer(raw.challenge),
		user: {
			...raw.user,
			id: base64urlToBuffer(raw.user.id),
		},
		excludeCredentials: Array.isArray(raw.excludeCredentials)
			? raw.excludeCredentials.map((cred) => ({
					...cred,
					id: base64urlToBuffer(cred.id),
				}))
			: undefined,
	});
}

/**
 * Convert JSON credential request options from the server into WebAuthn API types.
 * @param {Record<string, any>} raw
 * @returns {PublicKeyCredentialRequestOptions}
 */
function parseRequestOptions(raw) {
	return {
		...raw,
		challenge: base64urlToBuffer(raw.challenge),
		allowCredentials: Array.isArray(raw.allowCredentials)
			? raw.allowCredentials.map((cred) => ({
					...cred,
					id: base64urlToBuffer(cred.id),
				}))
			: undefined,
	};
}

/**
 * Run navigator.credentials.create and serialize the attestation response for go-webauthn.
 * @param {Record<string, any>} publicKey
 * @returns {Promise<Record<string, any>>}
 */
async function createPasskey(publicKey) {
	if (!navigator.credentials || typeof navigator.credentials.create !== "function") {
		throw new Error("Passkeys are not supported in this browser.");
	}
	const cred = /** @type {PublicKeyCredential | null} */ (
		await navigator.credentials.create({ publicKey: parseCreationOptions(publicKey) })
	);
	if (!cred) {
		throw new Error("Passkey registration was cancelled.");
	}
	const response = /** @type {AuthenticatorAttestationResponse} */ (cred.response);
	const transports = typeof response.getTransports === "function" ? response.getTransports() : [];
	return {
		id: cred.id,
		rawId: bufferToBase64url(cred.rawId),
		type: cred.type,
		authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
		clientExtensionResults: cred.getClientExtensionResults(),
		response: {
			attestationObject: bufferToBase64url(response.attestationObject),
			clientDataJSON: bufferToBase64url(response.clientDataJSON),
			transports,
		},
	};
}

/**
 * Run navigator.credentials.get and serialize the assertion response for go-webauthn.
 * @param {Record<string, any>} publicKey
 * @returns {Promise<Record<string, any>>}
 */
async function getPasskey(publicKey) {
	if (!navigator.credentials || typeof navigator.credentials.get !== "function") {
		throw new Error("Passkeys are not supported in this browser.");
	}
	const cred = /** @type {PublicKeyCredential | null} */ (
		await navigator.credentials.get({ publicKey: parseRequestOptions(publicKey) })
	);
	if (!cred) {
		throw new Error("Passkey verification was cancelled.");
	}
	const response = /** @type {AuthenticatorAssertionResponse} */ (cred.response);
	return {
		id: cred.id,
		rawId: bufferToBase64url(cred.rawId),
		type: cred.type,
		authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
		clientExtensionResults: cred.getClientExtensionResults(),
		response: {
			authenticatorData: bufferToBase64url(response.authenticatorData),
			clientDataJSON: bufferToBase64url(response.clientDataJSON),
			signature: bufferToBase64url(response.signature),
			userHandle: response.userHandle ? bufferToBase64url(response.userHandle) : undefined,
		},
	};
}

/**
 * Send a JSON POST request and decode the JSON response or error message.
 * @param {string} url
 * @param {Record<string, any> | undefined} body
 * @returns {Promise<Record<string, any>>}
 */
async function postJSON(url, body) {
	const res = await fetch(url, {
		method: "POST",
		credentials: "same-origin",
		headers: body !== undefined ? { "Content-Type": "application/json" } : {},
		body: body !== undefined ? JSON.stringify(body) : undefined,
	});
	const data = await res.json().catch(() => ({}));
	if (!res.ok) {
		throw new Error(typeof data.error === "string" && data.error ? data.error : `Request failed (${res.status})`);
	}
	return data;
}

/**
 * Show or clear an error message inside the closest [data-wa-error] element.
 * @param {HTMLElement} trigger
 * @param {string} message
 */
function setCeremonyError(trigger, message) {
	const scope = trigger.closest("section, main") || document;
	const failedEl = scope.querySelector("[data-wa-failed]");
	if (failedEl) {
		if (message) {
			scope.querySelector("[data-wa-prompt]")?.setAttribute("hidden", "");
			failedEl.removeAttribute("hidden");
		}
		return;
	}

	const el =
		trigger.closest("form")?.querySelector("[data-wa-error]") ||
		scope.querySelector("[data-wa-error]");
	if (!el) return;
	el.textContent = message;
	if (message) {
		el.removeAttribute("hidden");
	} else {
		el.setAttribute("hidden", "");
	}
}

/**
 * Format the generic MCP JSON config shown after invite completion.
 * @param {string} url
 * @param {string} token
 * @returns {string}
 */
function formatMCPSnippet(url, token) {
	return JSON.stringify(
		{
			url,
			transport: "streamable-http",
			headers: {
				Authorization: `Bearer ${token}`,
			},
		},
		null,
		2,
	);
}

/**
 * Execute a declarative WebAuthn ceremony wired via data-wa attributes.
 * @param {HTMLElement} trigger
 */
async function runCeremony(trigger) {
	const mode = trigger.dataset.wa;
	let beginURL = trigger.dataset.begin;
	let finishURL = trigger.dataset.finish;
	if (!mode || !beginURL || !finishURL) return;

	const button = /** @type {HTMLButtonElement | null} */ (
		trigger.matches("button") ? trigger : trigger.querySelector('button[type="submit"], button')
	);
	if (button?.disabled) return;

	setCeremonyError(trigger, "");

	/** @type {Record<string, any> | undefined} */
	let beginBody;
	if (trigger.dataset.usernameInput) {
		const input = /** @type {HTMLInputElement | null} */ (document.querySelector(trigger.dataset.usernameInput));
		const username = input ? input.value.trim() : "";
		if (!username) {
			setCeremonyError(trigger, "Username is required.");
			return;
		}
		if (beginURL.includes("{username}") || finishURL.includes("{username}")) {
			const encoded = encodeURIComponent(username);
			beginURL = beginURL.replace("{username}", encoded);
			finishURL = finishURL.replace("{username}", encoded);
		} else {
			beginBody = { username };
		}
	}

	let label = "";
	if (trigger.dataset.labelInput) {
		const input = /** @type {HTMLInputElement | null} */ (document.querySelector(trigger.dataset.labelInput));
		label = input ? input.value.trim() : "";
	}

	if (button) button.disabled = true;
	try {
		const begin = await postJSON(beginURL, beginBody);
		const credential =
			mode === "registration" ? await createPasskey(begin.publicKey) : await getPasskey(begin.publicKey);

		/** @type {Record<string, any>} */
		const finishBody = {
			challenge_id: begin.challenge_id,
			credential,
		};
		if (label) {
			finishBody.name = label;
		}

		const finished = await postJSON(finishURL, finishBody);

		if (trigger.dataset.redirect) {
			window.location.assign(trigger.dataset.redirect);
			return;
		}

		if (trigger.dataset.refresh && trigger.dataset.target) {
			const htmxApi = /** @type {any} */ (window).htmx;
			if (htmxApi && typeof htmxApi.ajax === "function") {
				await htmxApi.ajax("GET", trigger.dataset.refresh, {
					target: trigger.dataset.target,
					swap: "outerHTML",
				});
			} else {
				window.location.reload();
			}
			return;
		}

		if (trigger.dataset.inviteDone !== undefined) {
			const identityStep = document.querySelector('[data-step="identity"]');
			const mcpStep = document.querySelector('[data-step="mcp"]');
			if (identityStep) identityStep.setAttribute("hidden", "");
			if (mcpStep) {
				const urlEl = mcpStep.querySelector("[data-mcp-url]");
				const tokenEl = mcpStep.querySelector("[data-mcp-token]");
				const snippetEl = mcpStep.querySelector("[data-mcp-snippet]");
				if (urlEl) urlEl.textContent = finished.mcp_url || "";
				if (tokenEl) tokenEl.textContent = finished.mcp_token || "";
				if (snippetEl) snippetEl.textContent = formatMCPSnippet(finished.mcp_url || "", finished.mcp_token || "");
				mcpStep.removeAttribute("hidden");
			}
		}
	} catch (err) {
		const msg = err instanceof Error ? err.message : "Passkey operation failed.";
		setCeremonyError(trigger, msg);
	} finally {
		if (button) button.disabled = false;
	}
}

document.addEventListener("submit", (event) => {
	const form = /** @type {HTMLElement | null} */ (event.target);
	if (!form) return;
	if (form.matches("form[data-username-nav]")) {
		event.preventDefault();
		const input = /** @type {HTMLInputElement | null} */ (form.querySelector('input[name="username"]'));
		const username = input ? input.value.trim() : "";
		if (!username) return;
		window.location.assign(`/${encodeURIComponent(username)}`);
		return;
	}
	if (!form.matches("form[data-wa]")) return;
	event.preventDefault();
	void runCeremony(form);
});

document.addEventListener("click", (event) => {
	const target = /** @type {HTMLElement | null} */ (event.target);
	if (!target) return;

	const waButton = /** @type {HTMLElement | null} */ (target.closest("button[data-wa]"));
	if (waButton) {
		event.preventDefault();
		void runCeremony(waButton);
		return;
	}

	const copyBtn = /** @type {HTMLElement | null} */ (target.closest("[data-copy-target], [data-copy-text]"));
	if (copyBtn) {
		const sel = copyBtn.dataset.copyTarget;
		const text = sel ? document.querySelector(sel)?.textContent ?? "" : copyBtn.dataset.copyText ?? "";
		if (!text) return;
		void navigator.clipboard
			.writeText(text)
			.then(() => {
				const original = copyBtn.dataset.copyLabel || copyBtn.textContent || "Copy";
				copyBtn.dataset.copyLabel = original;
				copyBtn.textContent = "Copied";
				setTimeout(() => {
					copyBtn.textContent = original;
				}, 1500);
			})
			.catch(() => {
				setCeremonyError(copyBtn, "Failed to copy to clipboard.");
			});
		return;
	}

	const openBtn = /** @type {HTMLElement | null} */ (target.closest("[data-confirm-open]"));
	if (openBtn) {
		const id = openBtn.dataset.confirmOpen;
		if (!id) return;
		(openBtn.closest("[data-confirm-hide]") || openBtn).setAttribute("hidden", "");
		document.getElementById(id)?.removeAttribute("hidden");
		return;
	}

	const cancelBtn = /** @type {HTMLElement | null} */ (target.closest("[data-confirm-cancel]"));
	if (cancelBtn) {
		const id = cancelBtn.dataset.confirmCancel;
		if (!id) return;
		document.getElementById(id)?.setAttribute("hidden", "");
		const trigger = document.querySelector(`[data-confirm-open="${CSS.escape(id)}"]`);
		(trigger?.closest("[data-confirm-hide]") || trigger)?.removeAttribute("hidden");
	}
});

/**
 * Keep an autosized input wrapper's mirror span synced to its input text or placeholder.
 * @param {HTMLInputElement} input
 */
function syncAutosize(input) {
	const wrap = input.closest("[data-autosize]");
	const mirror = wrap?.querySelector("[data-autosize-mirror]");
	if (mirror) {
		mirror.textContent = input.value || input.placeholder || "";
	}
}

document.addEventListener("input", (event) => {
	const target = event.target;
	if (target instanceof HTMLInputElement && target.closest("[data-autosize]")) {
		syncAutosize(target);
	}
});

for (const input of document.querySelectorAll("[data-autosize] input")) {
	if (input instanceof HTMLInputElement) {
		syncAutosize(input);
	}
}
