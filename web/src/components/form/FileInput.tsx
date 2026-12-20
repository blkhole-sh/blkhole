import { createSignal, createUniqueId, Show } from "solid-js";

interface Props {
	label: string;
	accept?: string;
	hint?: string;
	error?: string;
	showError?: boolean;
	fileName: string;
	onChange: (file: File) => void;
}

export default function FileInput(props: Props) {
	const [dragOver, setDragOver] = createSignal(false);
	const inputId = createUniqueId();

	const handleDrop = (e: DragEvent) => {
		e.preventDefault();
		setDragOver(false);
		const file = e.dataTransfer?.files[0];
		if (file) props.onChange(file);
	};

	const activeError = () =>
		props.error ??
		(props.showError && !props.fileName ? "Required" : undefined);
	const message = () => activeError() ?? props.hint;
	const isError = () => !!activeError();

	return (
		<div class="flex flex-col gap-2">
			<p class="font-medium text-zinc-500 text-sm tracking-wider">
				{props.label}
			</p>
			<label
				for={inputId}
				class={[
					"border-2 border-dashed p-4 sm:p-8 text-center flex flex-col items-center gap-2 cursor-pointer",
					{
						"border-black": dragOver(),
						"border-zinc-200": !dragOver(),
					},
				]}
				onDragOver={(e) => {
					e.preventDefault();
					setDragOver(true);
				}}
				onDragLeave={() => setDragOver(false)}
				onDrop={handleDrop}
			>
				<Show
					when={props.fileName}
					fallback={
						<p class="text-sm text-zinc-400">Drop a file or click to browse</p>
					}
				>
					<p class="max-w-full [overflow-wrap:anywhere] text-sm text-black">
						{props.fileName}
					</p>
					<p class="text-xs text-zinc-400">Click to replace</p>
				</Show>
				<input
					id={inputId}
					type="file"
					accept={props.accept}
					style="display: none;"
					onChange={(e) => {
						const file = e.currentTarget.files?.[0];
						if (file) props.onChange(file);
					}}
				/>
			</label>
			<Show when={message()}>
				<p class={`text-xs ${isError() ? "text-red-700" : "text-zinc-400"}`}>
					{message()}
				</p>
			</Show>
		</div>
	);
}
