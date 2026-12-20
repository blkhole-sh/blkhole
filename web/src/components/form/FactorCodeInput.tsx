import { onSettled } from "solid-js";

export default function FactorCodeInput(props: {
	value: string;
	onInput: (value: string) => void;
	authenticatorOnly?: boolean;
	focus?: boolean;
}) {
	let input!: HTMLInputElement;
	onSettled(() => {
		if (props.focus) queueMicrotask(() => input.focus());
	});
	return (
		<label class="flex flex-col gap-2 text-sm font-medium">
			{props.authenticatorOnly
				? "6-digit authenticator code"
				: "Authenticator or recovery code"}
			<input
				ref={input}
				type="text"
				required
				autocomplete="one-time-code"
				autocapitalize="none"
				spellcheck={false}
				inputmode={props.authenticatorOnly ? "numeric" : "text"}
				pattern={props.authenticatorOnly ? "[0-9]{6}" : undefined}
				value={props.value}
				onInput={(e) => props.onInput(e.currentTarget.value)}
				class="border-b border-zinc-300 py-2 font-mono text-base"
			/>
		</label>
	);
}
