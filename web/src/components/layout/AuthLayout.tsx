import { useNavigate } from "@solidjs/router";
import { createEffect, type ParentProps, Show } from "solid-js";
import Sidebar from "~/components/layout/Sidebar";
import { useAuth } from "~/context/AuthContext";
import { createQuery } from "~/lib/hooks";

export default function AuthLayout(props: ParentProps) {
	const auth = useAuth();
	const navigate = useNavigate();
	const checked = createQuery(async () => {
		try {
			await auth.checkAuth();
			return true;
		} catch {
			return false;
		}
	});

	createEffect(
		() => ({ done: checked(), authenticated: auth.isAuthenticated() }),
		({ done, authenticated }) => {
			if (done && !authenticated) {
				navigate("/auth/signin", { replace: true });
			}
		},
	);

	return (
		<Show
			when={checked() && auth.isAuthenticated()}
			fallback={
				<Show when={checked() === false}>
					<main class="min-h-dvh flex flex-col gap-4 items-center justify-center">
						<p>Unable to verify your session.</p>
						<button type="button" onClick={() => checked.refetch()}>
							Try again
						</button>
					</main>
				</Show>
			}
		>
			<div class="min-h-dvh flex flex-col md:flex-row">
				<Sidebar />
				<div class="min-w-0 flex-1 flex flex-col">
					<div class="flex-1 flex flex-col">{props.children}</div>
				</div>
			</div>
		</Show>
	);
}
