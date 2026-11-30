import { useLocation } from "@solidjs/router";
import { createEffect, onCleanup } from "solid-js";

export function useScrollToHash(ready: () => boolean) {
	const location = useLocation();
	createEffect(() => {
		const id = location.hash.slice(1);
		if (!id || !ready()) return;
		const frame = requestAnimationFrame(() => {
			document
				.getElementById(id)
				?.scrollIntoView({ behavior: "smooth", block: "center" });
		});
		onCleanup(() => cancelAnimationFrame(frame));
	});
}
