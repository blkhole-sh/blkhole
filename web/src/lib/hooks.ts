import { useLocation } from "@solidjs/router";
import { createEffect, onCleanup } from "solid-js";

export function useScrollToHash(ready: () => boolean) {
	const location = useLocation();
	let handledId: string | undefined;
	createEffect(() => {
		const id = location.hash.slice(1);
		if (id === handledId) return;
		handledId = undefined;
		if (!id || !ready()) return;
		const frame = requestAnimationFrame(() => {
			const target = document.getElementById(id);
			if (!target) return;
			target.scrollIntoView({ behavior: "smooth", block: "center" });
			handledId = id;
		});
		onCleanup(() => cancelAnimationFrame(frame));
	});
}
