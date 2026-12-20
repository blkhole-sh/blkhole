import { createRouter } from "@solidjs/router";
import { render } from "@solidjs/web";
import { Errored, Loading, lazy, Show } from "solid-js";
import "virtual:uno.css";
import "./app.css";

// Lazy load routes for code splitting
const SignIn = lazy(() => import("./routes/auth/SignIn"));
const SignUp = lazy(() => import("./routes/auth/SignUp"));
const Dashboard = lazy(() => import("./routes/Dashboard"));
const Devices = lazy(() => import("./routes/Devices"));
const Lists = lazy(() => import("./routes/Lists"));
const Schedules = lazy(() => import("./routes/Schedules"));
const Blocked = lazy(() => import("./routes/Blocked"));
const Settings = lazy(() => import("./routes/Settings"));

// Keep layout/context eager loaded (needed immediately)
import AuthLayout from "./components/layout/AuthLayout";
import AuthProvider from "./context/AuthContext";
import {
	dnsRefreshPending,
	setDnsRefreshPending,
} from "./lib/dnsRefreshNotice";

const Router = createRouter({
	routes: [
		{ path: "/auth/signin", component: SignIn },
		{ path: "/auth/signup", component: SignUp },
		{ path: "/blocked", component: Blocked },
		{
			path: "/",
			component: AuthLayout,
			children: [
				{ path: "/", component: Dashboard },
				{ path: "/devices", component: Devices },
				{ path: "/lists", component: Lists },
				{ path: "/schedules", component: Schedules },
				{ path: "/settings", component: Settings },
			],
		},
	],
});

const root = document.getElementById("root");

if (!(root instanceof HTMLElement)) {
	throw new Error(
		"Root element not found. Did you forget to add it to your index.html? Or maybe the id attribute got misspelled?",
	);
}

render(
	() => (
		<AuthProvider>
			<div role="status">
				<Show when={dnsRefreshPending()}>
					<div class="fixed bottom-4 right-4 left-4 sm:left-auto z-50 max-w-lg flex items-center gap-4 border border-zinc-200 bg-white p-4 text-sm shadow">
						<p>
							Your change was saved. DNS refresh is pending; the server will
							retry automatically.
						</p>
						<button
							type="button"
							class="underline"
							onClick={() => setDnsRefreshPending(false)}
						>
							Dismiss
						</button>
					</div>
				</Show>
			</div>
			<Router>
				{(props) => (
					<Errored
						fallback={() => (
							<div role="alert" class="p-12 text-sm">
								<p>This page could not be loaded.</p>
								<button
									type="button"
									class="mt-4 underline"
									onClick={() => window.location.reload()}
								>
									Try again
								</button>
							</div>
						)}
					>
						<Loading
							fallback={
								<p role="status" class="p-12 text-sm text-zinc-500">
									Loading…
								</p>
							}
						>
							{props.children}
						</Loading>
					</Errored>
				)}
			</Router>
		</AuthProvider>
	),
	root,
);
