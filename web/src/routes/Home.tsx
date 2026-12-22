import { useNavigate } from "@solidjs/router";
import { createEffect, createSignal, For, Show } from "solid-js";
import {
	ApiError,
	beginAddPasskey,
	beginDeleteAccount,
	deleteDevice,
	deleteLogs,
	deletePasskey,
	finishAddPasskey,
	finishDeleteAccount,
	getMe,
	logout,
	type MeResponse,
	regenerateMCPToken,
	setLogging,
} from "~/lib/api";
import {
	buildMCPSnippet,
	MCP_CLIENT_TABS,
	type MCPClientTab,
} from "~/lib/mcpSnippets";
import { createPasskeyCredential, getPasskeyAssertion } from "~/lib/webauthn";

export default function Home() {
	const navigate = useNavigate();

	const [loading, setLoading] = createSignal(true);
	const [me, setMe] = createSignal<MeResponse | null>(null);
	const [landingUsername, setLandingUsername] = createSignal("");
	const [error, setError] = createSignal<string | null>(null);
	const [busy, setBusy] = createSignal(false);

	// MCP section state
	const [mcpTab, setMcpTab] = createSignal<MCPClientTab>("claude");
	const [revealedToken, setRevealedToken] = createSignal<string | undefined>(
		undefined,
	);
	const [copied, setCopied] = createSignal(false);
	const [confirmRegen, setConfirmRegen] = createSignal(false);

	// Passkeys section state
	const [passkeyLabel, setPasskeyLabel] = createSignal("");

	// Confirmation states for irreversible actions
	const [confirmDevice, setConfirmDevice] = createSignal<string | null>(null);
	const [confirmDeleteLogs, setConfirmDeleteLogs] = createSignal(false);
	const [confirmDeleteAccount, setConfirmDeleteAccount] = createSignal(false);

	async function loadSession() {
		setLoading(true);
		setError(null);
		try {
			const data = await getMe();
			setMe(data);
		} catch (err) {
			if (err instanceof ApiError && err.status === 401) {
				setMe(null);
			} else {
				setError(
					err instanceof Error ? err.message : "Failed to load account.",
				);
			}
		} finally {
			setLoading(false);
		}
	}

	createEffect(
		() => true,
		() => {
			void loadSession();
		},
	);

	function handleLandingSubmit(e: SubmitEvent) {
		e.preventDefault();
		const target = landingUsername().trim();
		if (!target) return;
		navigate(`/${encodeURIComponent(target)}`);
	}

	async function handleLogout() {
		setBusy(true);
		setError(null);
		try {
			await logout();
			setMe(null);
			setRevealedToken(undefined);
		} catch (err) {
			if (err instanceof ApiError && err.status === 401) {
				setMe(null);
				setRevealedToken(undefined);
				return;
			}
			setError(err instanceof Error ? err.message : "Failed to sign out.");
		} finally {
			setBusy(false);
		}
	}

	async function handleCopySnippet(mcpURL: string) {
		const text = buildMCPSnippet(mcpTab(), mcpURL, revealedToken());
		try {
			await navigator.clipboard.writeText(text);
			setCopied(true);
			setTimeout(() => setCopied(false), 1500);
		} catch {
			setError("Failed to copy to clipboard.");
		}
	}

	async function handleRegenerateToken() {
		setBusy(true);
		setError(null);
		try {
			const res = await regenerateMCPToken();
			setRevealedToken(res.mcp_token);
			setConfirmRegen(false);
		} catch (err) {
			setError(
				err instanceof Error ? err.message : "Failed to regenerate token.",
			);
		} finally {
			setBusy(false);
		}
	}

	async function handleAddPasskey(e: SubmitEvent) {
		e.preventDefault();
		setBusy(true);
		setError(null);
		try {
			const begin = await beginAddPasskey();
			const credential = await createPasskeyCredential(begin.publicKey);
			const res = await finishAddPasskey(
				begin.challenge_id,
				credential,
				passkeyLabel().trim() || undefined,
			);
			setPasskeyLabel("");
			setMe((prev) =>
				prev ? { ...prev, passkeys: [...prev.passkeys, res.passkey] } : prev,
			);
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to add passkey.");
		} finally {
			setBusy(false);
		}
	}

	async function handleRemovePasskey(id: string) {
		setBusy(true);
		setError(null);
		try {
			await deletePasskey(id);
			setMe((prev) =>
				prev
					? { ...prev, passkeys: prev.passkeys.filter((pk) => pk.id !== id) }
					: prev,
			);
		} catch (err) {
			setError(
				err instanceof Error ? err.message : "Failed to remove passkey.",
			);
		} finally {
			setBusy(false);
		}
	}

	async function handleRemoveDevice(name: string) {
		setBusy(true);
		setError(null);
		try {
			await deleteDevice(name);
			setConfirmDevice(null);
			setMe((prev) =>
				prev
					? { ...prev, devices: prev.devices.filter((d) => d.name !== name) }
					: prev,
			);
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to remove device.");
		} finally {
			setBusy(false);
		}
	}

	async function handleToggleLogging(enabled: boolean) {
		const previous = me()?.logging;
		setBusy(true);
		setError(null);
		setMe((prev) => (prev ? { ...prev, logging: enabled } : prev));
		try {
			const res = await setLogging(enabled);
			setMe((prev) => (prev ? { ...prev, logging: res.logging } : prev));
		} catch (err) {
			if (previous !== undefined) {
				setMe((prev) => (prev ? { ...prev, logging: previous } : prev));
			}
			setError(
				err instanceof Error ? err.message : "Failed to update logging.",
			);
		} finally {
			setBusy(false);
		}
	}

	async function handleDeleteLogs() {
		setBusy(true);
		setError(null);
		try {
			await deleteLogs();
			setConfirmDeleteLogs(false);
		} catch (err) {
			setError(err instanceof Error ? err.message : "Failed to delete logs.");
		} finally {
			setBusy(false);
		}
	}

	async function handleDeleteAccount() {
		setBusy(true);
		setError(null);
		try {
			const begin = await beginDeleteAccount();
			const credential = await getPasskeyAssertion(begin.publicKey);
			await finishDeleteAccount(begin.challenge_id, credential);
			setMe(null);
			setRevealedToken(undefined);
			setConfirmDeleteAccount(false);
		} catch (err) {
			setError(
				err instanceof Error ? err.message : "Failed to delete account.",
			);
		} finally {
			setBusy(false);
		}
	}

	return (
		<main>
			<Show when={!loading()} fallback={<p role="status">Loading…</p>}>
				<Show
					when={me()}
					fallback={
						<Show
							when={!error()}
							fallback={
								<section>
									<h1>blkhole</h1>
									<p role="alert">{error()}</p>
									<button type="button" onClick={() => void loadSession()}>
										RETRY
									</button>
								</section>
							}
						>
							<section>
								<h1>blkhole</h1>
								<p>Self-hosted encrypted DNS blocker.</p>
								<form onSubmit={handleLandingSubmit}>
									<label for="landing-username">USERNAME</label>
									<input
										id="landing-username"
										type="text"
										autocomplete="username"
										value={landingUsername()}
										onInput={(e) => setLandingUsername(e.currentTarget.value)}
										placeholder="username"
									/>
									<button type="submit">SIGN IN</button>
								</form>
							</section>
						</Show>
					}
				>
					{(user) => (
						<>
							<header>
								<span>blkhole</span>
								<span>{user().username}</span>
								<button
									type="button"
									disabled={busy()}
									onClick={() => void handleLogout()}
								>
									SIGN OUT
								</button>
							</header>

							<p>Manage devices, lists, schedules, and logs via your agent.</p>

							<Show when={error()}>{(msg) => <p role="alert">{msg()}</p>}</Show>

							<section aria-labelledby="section-mcp">
								<h2 id="section-mcp">MCP</h2>
								<p>{user().mcp_url}</p>
								<div role="tablist" aria-label="MCP client">
									<For each={MCP_CLIENT_TABS}>
										{(tab) => (
											<button
												type="button"
												role="tab"
												aria-selected={mcpTab() === tab.id ? "true" : "false"}
												onClick={() => setMcpTab(tab.id)}
											>
												{tab.label}
											</button>
										)}
									</For>
								</div>
								<pre>
									<code>
										{buildMCPSnippet(mcpTab(), user().mcp_url, revealedToken())}
									</code>
								</pre>
								<button
									type="button"
									onClick={() => void handleCopySnippet(user().mcp_url)}
								>
									{copied() ? "COPIED" : "COPY"}
								</button>

								<Show
									when={confirmRegen()}
									fallback={
										<button
											type="button"
											disabled={busy()}
											onClick={() => setConfirmRegen(true)}
										>
											REGENERATE TOKEN
										</button>
									}
								>
									<div>
										<p>Your previous MCP token stops working immediately.</p>
										<button
											type="button"
											disabled={busy()}
											onClick={() => void handleRegenerateToken()}
										>
											CONFIRM REGENERATE
										</button>
										<button
											type="button"
											disabled={busy()}
											onClick={() => setConfirmRegen(false)}
										>
											CANCEL
										</button>
									</div>
								</Show>
							</section>

							<section aria-labelledby="section-passkeys">
								<h2 id="section-passkeys">Passkeys</h2>
								<ul>
									<For each={user().passkeys}>
										{(pk) => (
											<li>
												<span>{pk.name}</span>
												<button
													type="button"
													disabled={busy() || user().passkeys.length <= 1}
													onClick={() => void handleRemovePasskey(pk.id)}
												>
													REMOVE
												</button>
											</li>
										)}
									</For>
								</ul>
								<form onSubmit={(e) => void handleAddPasskey(e)}>
									<label for="passkey-label">PASSKEY LABEL</label>
									<input
										id="passkey-label"
										type="text"
										value={passkeyLabel()}
										onInput={(e) => setPasskeyLabel(e.currentTarget.value)}
										placeholder="Optional label"
									/>
									<button type="submit" disabled={busy()}>
										ADD PASSKEY
									</button>
								</form>
							</section>

							<section aria-labelledby="section-devices">
								<h2 id="section-devices">Devices</h2>
								<Show
									when={user().devices.length > 0}
									fallback={<p>No devices configured.</p>}
								>
									<ul>
										<For each={user().devices}>
											{(device) => (
												<li>
													<span>
														{device.name} ({device.os})
													</span>
													<Show
														when={confirmDevice() === device.name}
														fallback={
															<button
																type="button"
																disabled={busy()}
																onClick={() => setConfirmDevice(device.name)}
															>
																REMOVE
															</button>
														}
													>
														<button
															type="button"
															disabled={busy()}
															onClick={() =>
																void handleRemoveDevice(device.name)
															}
														>
															CONFIRM REMOVE
														</button>
														<button
															type="button"
															disabled={busy()}
															onClick={() => setConfirmDevice(null)}
														>
															CANCEL
														</button>
													</Show>
												</li>
											)}
										</For>
									</ul>
								</Show>
							</section>

							<section aria-labelledby="section-logs">
								<h2 id="section-logs">Logs</h2>
								<label>
									<input
										type="checkbox"
										checked={user().logging}
										disabled={busy()}
										onChange={(e) =>
											void handleToggleLogging(e.currentTarget.checked)
										}
									/>
									Query logging
								</label>
								<Show
									when={confirmDeleteLogs()}
									fallback={
										<button
											type="button"
											disabled={busy()}
											onClick={() => setConfirmDeleteLogs(true)}
										>
											DELETE LOGS
										</button>
									}
								>
									<div>
										<p>Permanent. All stored query logs will be deleted.</p>
										<button
											type="button"
											disabled={busy()}
											onClick={() => void handleDeleteLogs()}
										>
											CONFIRM DELETE LOGS
										</button>
										<button
											type="button"
											disabled={busy()}
											onClick={() => setConfirmDeleteLogs(false)}
										>
											CANCEL
										</button>
									</div>
								</Show>
							</section>

							<section aria-labelledby="section-delete-account">
								<h2 id="section-delete-account">Delete Account</h2>
								<Show
									when={confirmDeleteAccount()}
									fallback={
										<button
											type="button"
											disabled={busy()}
											onClick={() => setConfirmDeleteAccount(true)}
										>
											DELETE ACCOUNT
										</button>
									}
								>
									<div>
										<p>Permanent. Your devices lose DNS immediately.</p>
										<button
											type="button"
											disabled={busy()}
											onClick={() => void handleDeleteAccount()}
										>
											CONFIRM WITH PASSKEY
										</button>
										<button
											type="button"
											disabled={busy()}
											onClick={() => setConfirmDeleteAccount(false)}
										>
											CANCEL
										</button>
									</div>
								</Show>
							</section>
						</>
					)}
				</Show>
			</Show>
		</main>
	);
}
