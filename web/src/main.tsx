import { createRouter } from "@solidjs/router";
import { render } from "@solidjs/web";
import { Errored, Loading, lazy } from "solid-js";
import "virtual:uno.css";
import "./app.css";

const Blocked = lazy(() => import("./routes/Blocked"));
const Home = lazy(() => import("./routes/Home"));
const Invite = lazy(() => import("./routes/Invite"));
const Login = lazy(() => import("./routes/Login"));

const Router = createRouter({
	routes: [
		{ path: "/blocked", component: Blocked },
		{ path: "/i/:hash", component: Invite },
		{ path: "/", component: Home },
		{ path: "/:username", component: Login },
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
		<Router>
			{(props) => (
				<Errored
					fallback={() => (
						<div role="alert">
							<p>This page could not be loaded.</p>
							<button type="button" onClick={() => window.location.reload()}>
								Try again
							</button>
						</div>
					)}
				>
					<Loading fallback={<p role="status">Loading…</p>}>
						{props.children}
					</Loading>
				</Errored>
			)}
		</Router>
	),
	root,
);
