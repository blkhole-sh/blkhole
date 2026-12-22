import { useParams } from "@solidjs/router";
import { createEffect, createSignal, For, Match, Show, Switch } from "solid-js";
import {
	ApiError,
	beginInvite,
	finishInvite,
	getInvite,
	type InviteFinishResult,
	type InviteInfo,
} from "~/lib/api";
import {
	buildMCPSnippet,
	MCP_CLIENT_TABS,
	type MCPClientTab,
} from "~/lib/mcpSnippets";
import { createPasskeyCredential } from "~/lib/webauthn";

type InviteStep = "loading" | "expired" | "error" | "identity" | "mcp" | "done";

export default function Invite() {
	const params = useParams<{ hash: string }>();

	const [step, setStep] = createSignal<InviteStep>("loading");
	const [invite, setInvite] = createSignal<InviteInfo | null>(null);
	const [username, setUsername] = createSignal("");
	const [result, setResult] = createSignal<InviteFinishResult | null>(null);
	const [mcpTab, setMcpTab] = createSignal<MCPClientTab>("claude");
	const [copied, setCopied] = createSignal(false);
	const [busy, setBusy] = createSignal(false);
	const [error, setError] = createSignal<string | null>(null);
	const [retryNonce, setRetryNonce] = createSignal(0);

	createEffect(
		() => ({ hash: params.hash, attempt: retryNonce() }),
		({ hash }) => {
			if (!hash) {
				setStep("expired");
				return;
			}
			let cancelled = false;
			setStep("loading");
			setError(null);

			void getInvite(hash).then(
				(info) => {
					if (cancelled) return;
					setInvite(info);
					setUsername(info.username ?? "");
					setStep("identity");
				},
				(err: unknown) => {
					if (cancelled) return;
					if (err instanceof ApiError && err.status === 404) {
						setStep("expired");
						return;
					}
					setError(
						err instanceof Error
							? err.message
							: "Could not load invite. Please try again.",
					);
					setStep("error");
				},
			);

			return () => {
				cancelled = true;
			};
		},
	);

	async function handleRegister(e?: SubmitEvent) {
		e?.preventDefault();
		const hash = params.hash;
		const info = invite();
		if (!hash || !info) return;

		const chosen = info.mode === "open" ? username().trim() : undefined;
		if (info.mode === "open" && !chosen) {
			setError("Username is required.");
			return;
		}

		setBusy(true);
		setError(null);
		try {
			const begin = await beginInvite(hash, chosen);
			const credential = await createPasskeyCredential(begin.publicKey);
			const finished = await finishInvite(hash, begin.challenge_id, credential);
			setResult(finished);
			setStep("mcp");
		} catch (err) {
			setError(
				err instanceof Error ? err.message : "Passkey registration failed.",
			);
		} finally {
			setBusy(false);
		}
	}

	async function handleCopy() {
		const finished = result();
		if (!finished) return;
		const snippet = buildMCPSnippet(
			mcpTab(),
			finished.mcp_url,
			finished.mcp_token,
		);
		try {
			await navigator.clipboard.writeText(snippet);
			setCopied(true);
			setTimeout(() => setCopied(false), 1500);
		} catch {
			setError("Failed to copy to clipboard.");
		}
	}

	function previewHost(): string {
		const domain = invite()?.domain;
		if (domain) return domain;
		return window.location.host;
	}

	return (
		<main>
			<Switch>
				<Match when={step() === "loading"}>
					<p role="status">Loading…</p>
				</Match>

				<Match when={step() === "expired"}>
					<p>EXPIRED</p>
					<h1>Invite no longer valid.</h1>
					<p>Ask your admin for a new one.</p>
				</Match>

				<Match when={step() === "error"}>
					<h1>Could not load invite.</h1>
					<Show when={error()}>{(msg) => <p role="alert">{msg()}</p>}</Show>
					<button type="button" onClick={() => setRetryNonce((n) => n + 1)}>
						RETRY
					</button>
				</Match>

				<Match when={step() === "identity" && invite()}>
					{(info) => (
						<Switch>
							<Match when={info().mode === "open"}>
								<p>INVITATION</p>
								<h1>Hello, human.</h1>
								<p>You've been invited to blkhole.</p>
								<form onSubmit={(e) => void handleRegister(e)}>
									<label for="invite-username">USERNAME</label>
									<input
										id="invite-username"
										type="text"
										autocomplete="username"
										value={username()}
										onInput={(e) => setUsername(e.currentTarget.value)}
										placeholder="username"
									/>
									<p>
										{previewHost()}/{username().trim() || "username"}
									</p>
									<Show when={error()}>
										{(msg) => <p role="alert">{msg()}</p>}
									</Show>
									<button type="submit" disabled={busy()}>
										CONTINUE WITH PASSKEY
									</button>
								</form>
							</Match>

							<Match when={info().mode === "named"}>
								<p>INVITATION</p>
								<h1>Hello, {info().username}.</h1>
								<p>You've been invited to blkhole.</p>
								<Show when={error()}>
									{(msg) => <p role="alert">{msg()}</p>}
								</Show>
								<button
									type="button"
									disabled={busy()}
									onClick={() => void handleRegister()}
								>
									CONFIRM WITH PASSKEY
								</button>
							</Match>

							<Match when={info().mode === "recovery"}>
								<p>RECOVERY</p>
								<h1>Welcome back, {info().username}.</h1>
								<p>Auth was reset. Devices and rules remain.</p>
								<Show when={error()}>
									{(msg) => <p role="alert">{msg()}</p>}
								</Show>
								<button
									type="button"
									disabled={busy()}
									onClick={() => void handleRegister()}
								>
									SET NEW PASSKEY
								</button>
							</Match>
						</Switch>
					)}
				</Match>

				<Match when={step() === "mcp" && result()}>
					{(finished) => (
						<>
							<p>MCP SETUP</p>
							<h1>Connect your agent.</h1>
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
									{buildMCPSnippet(
										mcpTab(),
										finished().mcp_url,
										finished().mcp_token,
									)}
								</code>
							</pre>
							<Show when={error()}>{(msg) => <p role="alert">{msg()}</p>}</Show>
							<button type="button" onClick={() => void handleCopy()}>
								{copied() ? "COPIED" : "COPY"}
							</button>
							<button type="button" onClick={() => setStep("done")}>
								DONE
							</button>
						</>
					)}
				</Match>

				<Match when={step() === "done"}>
					<p>ALL SET</p>
					<h1>Run /onboarding in your agent.</h1>
					<p>Your agent handles everything from here.</p>
				</Match>
			</Switch>
		</main>
	);
}
