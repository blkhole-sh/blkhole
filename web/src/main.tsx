import { createRouter } from "@solidjs/router";
import { render } from "@solidjs/web";
import { lazy } from "solid-js";
import "virtual:uno.css";
import "./app.css";

const Blocked = lazy(() => import("./routes/Blocked"));

const Router = createRouter({
	routes: [
		{ path: "/blocked", component: Blocked },
		{ path: "*", component: Blocked },
	],
});

const root = document.getElementById("root");

if (!(root instanceof HTMLElement)) {
	throw new Error("Root element not found.");
}

render(() => <Router>{(props) => props.children}</Router>, root);
