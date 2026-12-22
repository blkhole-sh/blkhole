import { useNavigate, useParams } from "@solidjs/router";
import { createEffect, createSignal, Match, Show, Switch } from "solid-js";
import {
	ApiError,
	beginLogin,
	checkLoginUser,
	finishLogin,
	getMe,
} from "~/lib/api";
import { getPasskeyAssertion } from "~/lib/webauthn";

type LoginState = "loading" | "ready" | "not_found";

export default function Login() {
	const params = useParams<{ username: string }>();
	const navigate = useNavigate();

	const [state, setState] = createSignal<LoginState>("loading");
	const [busy, setBusy] = createSignal(false);
	const [error, setError] = createSignal<string | null>(null);

	createEffect(
		() => params.username,
		(username) => {
			if (!username) {
				setState("not_found");
				return;
			}
			let cancelled = false;
			setState("loading");
			setError(null);

			void (async () => {
				// Redirect straight to setup when already authenticated.
				try {
					await getMe();
					if (!cancelled) {
						navigate("/", { replace: true });
					}
					return;
				} catch {
					// Not signed in; proceed to check whether this username exists.
				}

				try {
					await checkLoginUser(username);
					if (!cancelled) {
						setState("ready");
					}
				} catch (err) {
					if (cancelled) return;
					if (err instanceof ApiError && err.status === 404) {
						setState("not_found");
					} else {
						setError(
							err instanceof Error ? err.message : "Unable to load sign-in.",
						);
						setState("ready");
					}
				}
			})();

			return () => {
				cancelled = true;
			};
		},
	);

	async function handleLogin() {
		const username = params.username;
		if (!username) return;
		setBusy(true);
		setError(null);
		try {
			const begin = await beginLogin(username);
			const credential = await getPasskeyAssertion(begin.publicKey);
			await finishLogin(username, begin.challenge_id, credential);
			navigate("/", { replace: true });
		} catch (err) {
			setError(err instanceof Error ? err.message : "Passkey sign-in failed.");
		} finally {
			setBusy(false);
		}
	}

	return (
		<main>
			<Switch>
				<Match when={state() === "loading"}>
					<p role="status">Loading…</p>
				</Match>
				<Match when={state() === "not_found"}>
					<h1>Nothing here.</h1>
				</Match>
				<Match when={state() === "ready"}>
					<p>SIGN IN</p>
					<h1>Hello, {params.username}.</h1>
					<p>Please confirm it's you.</p>
					<Show when={error()}>{(msg) => <p role="alert">{msg()}</p>}</Show>
					<button
						type="button"
						disabled={busy()}
						onClick={() => void handleLogin()}
					>
						CONTINUE WITH PASSKEY
					</button>
					<footer>Lost access? Ask your admin for a reset.</footer>
				</Match>
			</Switch>
		</main>
	);
}
