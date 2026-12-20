import type { JSX } from "@solidjs/web";
import { type ParentProps, Show } from "solid-js";

function Title(props: ParentProps) {
	return <p class="text-sm text-zinc-700">{props.children}</p>;
}

interface InstructionsProps extends ParentProps {
	heading?: string;
	note?: JSX.Element;
}

function Instructions(props: InstructionsProps) {
	return (
		<div class="bg-zinc-50 p-4 flex flex-col gap-4 text-sm">
			<p class="mb-2 font-medium text-zinc-700 tracking-wider">
				{props.heading ?? "SETUP INSTRUCTIONS"}
			</p>
			<ol class="list-decimal list-inside space-y-4 text-zinc-600">
				{props.children}
			</ol>
			<Show when={props.note}>
				<p class="text-xs text-zinc-500">{props.note}</p>
			</Show>
		</div>
	);
}

Instructions.Title = Title;
Instructions.Code = (props: ParentProps) => (
	<code class="my-2 block whitespace-pre-wrap [overflow-wrap:anywhere] text-xs text-zinc-800">
		{props.children}
	</code>
);
export default Instructions;
