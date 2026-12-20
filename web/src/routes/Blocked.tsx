import { Show } from "solid-js";
import Logo from "~/components/ui/Logo";
import { getQuote } from "~/lib/api";
import { createQuery } from "~/lib/hooks";

export default function Blocked() {
	const quote = createQuery(getQuote);

	return (
		<div class="relative min-h-dvh px-5 py-6 md:px-24 md:py-8 flex flex-col md:items-center md:justify-center">
			<a href="/" class="text-black self-start md:absolute md:top-8 md:left-24">
				<Logo class="h-5" />
			</a>
			<div class="w-full md:w-9/12 my-8 md:my-0 flex-1 md:flex-none flex flex-col items-center justify-center [overflow-wrap:anywhere]">
				<p class="mb-8 text-zinc-500 text-sm text-center tracking-wider">
					THIS PAGE HAS BEEN BLOCKED.
				</p>
				<Show when={quote.ready ? quote() : undefined}>
					{(q) => (
						<>
							<p class="mb-4 font-display text-2xl text-center">
								"{q().quote}"
							</p>
							<p class="mb-8 font-display text-zinc-500 text-lg text-center">
								~{q().author}
							</p>
						</>
					)}
				</Show>
			</div>
		</div>
	);
}
