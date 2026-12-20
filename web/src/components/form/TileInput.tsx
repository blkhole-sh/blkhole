import type { JSX } from "@solidjs/web";
import { For, Show } from "solid-js";

export interface TileOption {
	value: string;
	label: string;
	icon: () => JSX.Element;
}

interface Props {
	label?: string;
	options: TileOption[];
	value: string;
	onChange: (value: string) => void;
	error?: string;
}

export default function TileInput(props: Props) {
	return (
		<div class="flex flex-col gap-1">
			<Show when={props.label}>
				<p class="font-medium text-zinc-500 text-sm tracking-wider">
					{props.label}
				</p>
			</Show>
			<div class="grid grid-cols-[repeat(auto-fit,minmax(min(5rem,100%),1fr))] gap-2 pt-2">
				<For each={props.options}>
					{(option) => (
						<button
							type="button"
							onClick={() => props.onChange(option.value)}
							class={[
								"flex flex-col items-center gap-2 px-2 py-3 sm:px-3 border cursor-pointer",
								{
									"border-black text-black": props.value === option.value,
									"border-zinc-200 text-zinc-400 hover:border-zinc-400":
										props.value !== option.value,
								},
							]}
						>
							{option.icon()}
							<span class="text-xs tracking-wider">{option.label}</span>
						</button>
					)}
				</For>
			</div>
			<Show when={props.error}>
				<p class="text-xs text-red-700">{props.error}</p>
			</Show>
		</div>
	);
}
