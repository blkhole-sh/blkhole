import { createSignal, onCleanup, Show } from "solid-js";
import { useAuth } from "~/context/AuthContext";
import {
	APIError,
	confirmTwoFactor,
	disableTwoFactor,
	startTwoFactor,
} from "~/lib/api";
import FactorCodeInput from "../form/FactorCodeInput";
import ActionButton from "../ui/ActionButton";
import ButtonSolid from "../ui/ButtonSolid";

export default function TwoFactorSettings() {
	const auth = useAuth();
	const enabled = () => auth.user()?.twoFactorEnabled === true;
	const [password, setPassword] = createSignal("");
	const [secret, setSecret] = createSignal("");
	const [code, setCode] = createSignal("");
	const [codes, setCodes] = createSignal<string[]>([]);
	const [busy, setBusy] = createSignal(false);
	const [error, setError] = createSignal("");
	const [copyStatus, setCopyStatus] = createSignal("");
	let dialog!: HTMLDialogElement;
	let recoveryField!: HTMLTextAreaElement;
	const clear = () => {
		setPassword("");
		setSecret("");
		setCode("");
		setCodes([]);
		setError("");
		setCopyStatus("");
	};
	// Do not restore keys/codes from the browser back-forward cache. A confirmed
	// enrollment already invalidated the session, even if the user leaves here.
	const leave = () => {
		const confirmed = codes().length > 0;
		clear();
		dialog.close();
		if (confirmed) void auth.logout();
	};
	window.addEventListener("pagehide", leave);
	onCleanup(() => {
		window.removeEventListener("pagehide", leave);
		leave();
	});

	const submit = async (event: Event) => {
		event.preventDefault();
		if (busy() || codes().length) return;
		setBusy(true);
		setError("");
		try {
			if (enabled()) {
				await disableTwoFactor(password(), code().trim());
				clear();
				await auth.logout();
			} else if (secret()) {
				const result = await confirmTwoFactor(code().trim());
				if (!dialog.open) {
					await auth.logout();
					return;
				}
				setSecret("");
				setCodes(result.recoveryCodes);
				queueMicrotask(() => recoveryField?.focus());
			} else {
				const result = await startTwoFactor(password());
				if (dialog.open) setSecret(result.secret);
			}
		} catch (err) {
			if (err instanceof APIError && err.status === 409) {
				setSecret("");
				setError(
					"Setup expired or the account changed. Close this dialog and reload Settings before trying again.",
				);
			} else if (err instanceof APIError && err.status === 429) {
				setError("Too many attempts. Wait before trying again.");
			} else if (err instanceof APIError && err.status === 403) {
				setError(
					secret()
						? "Code not accepted. Enter the current code from your app."
						: enabled()
							? "Password or code not accepted."
							: "Password not accepted.",
				);
			} else
				setError(
					"Unable to update two-factor authentication. Please try again.",
				);
		} finally {
			setPassword("");
			setCode("");
			setBusy(false);
		}
	};
	const copy = async () => {
		try {
			await navigator.clipboard.writeText(codes().join("\n"));
			setCopyStatus("Copied recovery codes.");
		} catch {
			recoveryField?.select();
			setCopyStatus("Copy the selected codes manually.");
		}
	};

	return (
		<div class="flex flex-col items-start gap-2">
			<h3 class="font-medium text-sm tracking-wider text-zinc-700">
				TWO-FACTOR AUTHENTICATION
			</h3>
			<p class="text-sm text-zinc-600">
				{enabled()
					? "Your authenticator app is enabled."
					: "Add an authenticator app to protect your sign-in."}
			</p>
			<ActionButton onclick={() => dialog.showModal()}>
				{enabled()
					? "DISABLE TWO-FACTOR AUTHENTICATION"
					: "SET UP AUTHENTICATOR"}
			</ActionButton>
			<dialog
				ref={dialog}
				aria-labelledby="two-factor-title"
				onClose={clear}
				onCancel={(e) => {
					if (busy() || codes().length) e.preventDefault();
				}}
				class="fixed inset-0 m-auto w-full max-w-md max-h-[90dvh] overflow-y-auto p-6 sm:p-8 backdrop:bg-black/30"
			>
				<h2 id="two-factor-title" class="font-display text-2xl mb-4">
					{codes().length
						? "Save your recovery codes"
						: enabled()
							? "Disable two-factor authentication"
							: "Set up an authenticator app"}
				</h2>
				<Show
					when={codes().length}
					fallback={
						<form onSubmit={submit} autocomplete="off">
							<fieldset disabled={busy()} class="flex flex-col gap-5 min-w-0">
								<Show
									when={!secret()}
									fallback={
										<>
											<p class="text-sm">
												In your authenticator app, add a time-based account
												named blkhole and enter this setup key:
											</p>
											<code class="break-all select-all bg-zinc-100 p-3 text-base">
												{secret()}
											</code>
											<p class="text-sm">
												Enter the app’s code to finish setup. This signs you out
												on all devices.
											</p>
										</>
									}
								>
									<p class="text-sm">
										{enabled()
											? "Enter your password and a code to disable two-factor authentication and sign out on all devices."
											: "Confirm your current password to get a setup key."}
									</p>
									<label class="flex flex-col gap-2 text-sm font-medium">
										Current password
										<input
											type="password"
											autocomplete="current-password"
											required
											value={password()}
											onInput={(e) => setPassword(e.currentTarget.value)}
											class="border-b border-zinc-300 py-2 text-base"
										/>
									</label>
								</Show>
								<Show when={secret() || enabled()}>
									<FactorCodeInput
										value={code()}
										onInput={setCode}
										authenticatorOnly={!enabled()}
										focus={!!secret()}
									/>
								</Show>
								<Show when={error()}>
									<p role="alert" class="text-sm text-red-700">
										{error()}
									</p>
								</Show>
								<div class="flex flex-wrap justify-end items-center gap-4">
									<ActionButton onclick={() => dialog.close()}>
										CANCEL
									</ActionButton>
									<ButtonSolid type="submit">
										{enabled()
											? "DISABLE"
											: secret()
												? "VERIFY AND ENABLE"
												: "GET SETUP KEY"}
									</ButtonSolid>
								</div>
							</fieldset>
						</form>
					}
				>
					<div class="flex flex-col gap-4">
						<p class="text-sm">
							Two-factor authentication is now enabled. Keep these codes
							somewhere safe. Each works once if you lose access to your
							authenticator. They won’t be shown again.
						</p>
						<textarea
							ref={recoveryField}
							aria-label="Recovery codes"
							readonly
							autocomplete="off"
							spellcheck={false}
							rows={codes().length}
							value={codes().join("\n")}
							class="w-full bg-zinc-100 p-3 font-mono text-base"
						/>
						<ActionButton onclick={copy}>COPY RECOVERY CODES</ActionButton>
						<p role="status" class="text-sm">
							{copyStatus()}
						</p>
						<ButtonSolid onclick={leave}>
							I’VE SAVED MY CODES – SIGN IN AGAIN
						</ButtonSolid>
					</div>
				</Show>
			</dialog>
		</div>
	);
}
