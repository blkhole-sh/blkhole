import type { JSX } from "@solidjs/web";
import { Show } from "solid-js";
import ActionButton from "../ui/ActionButton";

interface Props {
	title: string;
	description: string;
	cta?: string | undefined;
	onCTA?: (() => void) | undefined;
	actions?: JSX.Element | undefined;
}

export default function Navbar(props: Props) {
	return (
		<header class="flex flex-col items-start gap-3 px-4 py-4 sm:flex-row sm:flex-wrap sm:items-center sm:justify-between sm:px-6 lg:sticky lg:top-0 lg:z-10 lg:h-16 lg:flex-nowrap lg:gap-12 lg:px-12 lg:py-0 border-b border-zinc-200 bg-white">
			<div class="min-w-0 flex flex-col gap-1 sm:flex-1 lg:flex-row lg:items-center lg:gap-0">
				<h1 class="flex-shrink-0 font-display text-2xl leading-tight tracking-tight">
					{props.title}
				</h1>
				<div class="min-w-0 flex flex-1 flex-row items-center overflow-hidden">
					<span class="hidden lg:block w-6 flex-shrink-0" />
					<span class="hidden lg:block w-px h-5 flex-shrink-0 bg-zinc-200" />
					<p class="min-w-0 flex-1 lg:ml-6 lg:truncate text-sm text-zinc-500">
						{props.description}
					</p>
				</div>
			</div>
			<div class="max-w-full flex flex-wrap items-center gap-4 lg:gap-6">
				<Show when={props.cta}>
					<ActionButton onclick={() => props.onCTA?.()}>
						{props.cta}
					</ActionButton>
				</Show>
				<Show when={props.actions}>{props.actions}</Show>
			</div>
		</header>
	);
}
