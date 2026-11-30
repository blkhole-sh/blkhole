import { useNavigate } from "@solidjs/router";
import { createEffect, createResource, type ParentProps, Show } from "solid-js";
import Sidebar from "~/components/layout/Sidebar";
import { useAuth } from "~/context/AuthContext";

export default function AuthLayout(props: ParentProps) {
	const auth = useAuth();
	const navigate = useNavigate();
	const [checked, { refetch }] = createResource(async () => {
		try {
			await auth.checkAuth();
			return true;
		} catch {
			return false;
		}
	});

	createEffect(() => {
		if (checked() && !auth.isAuthenticated()) {
			navigate("/auth/signin", { replace: true });
		}
	});

	return (
		<Show
			when={checked() && auth.isAuthenticated()}
			fallback={
				<Show when={checked() === false}>
					<main class="min-h-dvh flex flex-col gap-4 items-center justify-center">
						<p>Unable to verify your session.</p>
						<button type="button" onClick={() => refetch()}>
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
