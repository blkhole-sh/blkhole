import { type ParentProps, Show } from "solid-js";

interface TagProps extends ParentProps {
	onclick?: () => void;
}

export default function Tag(props: TagProps) {
	return (
		<Show
			when={props.onclick}
			fallback={
				<div class="px-2 py-1 font-medium bg-zinc-100 text-black text-sm">
					{props.children}
				</div>
			}
		>
			{(handleClick) => (
				<button
					type="button"
					class="px-2 py-1 font-medium bg-zinc-100 text-black text-sm cursor-pointer"
					onClick={() => handleClick()()}
				>
					{props.children}
				</button>
			)}
		</Show>
	);
}
