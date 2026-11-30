import { useNavigate } from "@solidjs/router";
import { createSignal, onCleanup, Show } from "solid-js";
import FactorCodeInput from "~/components/form/FactorCodeInput";
import TextInput from "~/components/form/TextInput";
import AuthForm from "~/components/layout/AuthForm";
import { useAuth } from "~/context/AuthContext";
import { APIError } from "~/lib/api";
import { validateEmail, validatePassword } from "~/lib/authFields";

export default function SignIn() {
	const [email, setEmail] = createSignal("");
	const [password, setPassword] = createSignal("");
	const [code, setCode] = createSignal("");
	const [needsCode, setNeedsCode] = createSignal(false);
	const [submitted, setSubmitted] = createSignal(false);
	const [busy, setBusy] = createSignal(false);
	const [error, setError] = createSignal<string>();
	const auth = useAuth();
	const navigate = useNavigate();
	const reset = () => {
		setNeedsCode(false);
		setPassword("");
		setCode("");
		setSubmitted(false);
		setError(undefined);
	};
	let active = true;
	window.addEventListener("pagehide", reset);
	onCleanup(() => {
		active = false;
		window.removeEventListener("pagehide", reset);
		reset();
	});

	const handleSignIn = async (e: Event) => {
		e.preventDefault();
		if (busy()) return;
		setSubmitted(true);
		setError(undefined);
		if (
			validateEmail(email()) ||
			validatePassword(password()) ||
			(needsCode() && !code().trim())
		)
			return;
		setBusy(true);
		try {
			const result = await auth.login(
				email().trim(),
				password(),
				needsCode() ? code().trim() : undefined,
			);
			if (!active) return;
			if (result === "requiresTwoFactor") {
				setNeedsCode(true);
			} else {
				reset();
				navigate("/");
			}
		} catch (err) {
			setError(
				err instanceof APIError && err.status === 429
					? "Too many attempts. Wait before trying again."
					: err instanceof APIError && err.status === 401
						? needsCode()
							? "Code not accepted. Try a new authenticator code or an unused recovery code."
							: "Email or password is incorrect."
						: "Unable to sign in. Please try again.",
			);
		} finally {
			setCode("");
			setBusy(false);
		}
	};

	return (
		<AuthForm
			onSubmit={handleSignIn}
			busy={busy()}
			submitLabel={needsCode() ? "VERIFY AND SIGN IN" : "SIGN IN"}
			footer={
				<Show
					when={needsCode()}
					fallback={<a href="/auth/signup">Create an account</a>}
				>
					<button type="button" disabled={busy()} onClick={reset}>
						Back to password
					</button>
				</Show>
			}
		>
			<Show
				when={needsCode()}
				fallback={
					<>
						<TextInput
							label="EMAIL"
							type="email"
							placeholder="you@example.com"
							value={email()}
							onInput={(e) => setEmail(e.currentTarget.value)}
							validate={validateEmail}
							showError={submitted()}
						/>
						<TextInput
							label="PASSWORD"
							type="password"
							placeholder="••••••••"
							value={password()}
							onInput={(e) => setPassword(e.currentTarget.value)}
							validate={validatePassword}
							showError={submitted()}
						/>
					</>
				}
			>
				<h1 class="font-display text-2xl">Two-factor sign-in</h1>
				<p class="text-sm text-zinc-600">
					Enter the current code from your authenticator app or one of your
					saved recovery codes.
				</p>
				<FactorCodeInput value={code()} onInput={setCode} focus />
			</Show>
			<Show when={error()}>
				<p role="alert" class="text-sm text-red-700 -mt-2">
					{error()}
				</p>
			</Show>
		</AuthForm>
	);
}
