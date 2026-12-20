export interface Tab<T extends string = string> {
	key: T;
	label: string;
}

interface Props<T extends string> {
	tabs: Tab<T>[];
	active: T;
	onChange: (key: T) => void;
}

export default function TabBar<T extends string>(props: Props<T>) {
	return (
		<div class="flex flex-wrap gap-x-3 sm:gap-x-6 border-b border-zinc-200">
			{props.tabs.map((tab) => (
				<button
					type="button"
					onClick={() => props.onChange(tab.key)}
					class={[
						"max-sm:min-h-11 pb-2 text-sm tracking-wider cursor-pointer",
						{
							"border-b-2 border-black text-black -mb-px":
								props.active === tab.key,
							"text-zinc-400": props.active !== tab.key,
						},
					]}
				>
					{tab.label}
				</button>
			))}
		</div>
	);
}
