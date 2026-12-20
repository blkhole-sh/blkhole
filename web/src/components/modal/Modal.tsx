import { createEffect, type ParentProps } from "solid-js";
import XMark from "../icons/XMark";
import ActionButton from "../ui/ActionButton";
import ButtonGhost from "../ui/ButtonGhost";
import ButtonSolid from "../ui/ButtonSolid";

interface Props extends ParentProps {
	title: string;
	open: boolean;
	onClose: () => void;
	onConfirm: () => void;
	confirmLabel?: string;
}

export default function Modal(props: Props) {
	let ref!: HTMLDialogElement;

	createEffect(
		() => props.open,
		(open) => {
			if (open && !ref.open) {
				ref.showModal();
				// Focus the dialog itself to prevent auto-focus on close button
				setTimeout(() => ref.focus(), 0);
			} else if (!open && ref.open) {
				ref.close();
			}
		},
	);

	const handleSubmit = (e: Event) => {
		e.preventDefault();
		props.onConfirm();
	};

	return (
		<dialog
			ref={ref}
			onClose={props.onClose}
			class="fixed inset-0 m-auto w-[calc(100%-1.5rem)] max-w-lg max-h-[90dvh] backdrop:bg-black/30 backdrop:backdrop-blur-sm outline-none"
		>
			<form
				onSubmit={handleSubmit}
				class="flex flex-col max-h-inherit overflow-y-auto overscroll-contain divide-y divide-zinc-100 [@media(max-height:24rem)]:block"
			>
				<div class="p-4 sm:p-8 flex justify-between items-start gap-3 shrink-0">
					<h2 class="font-display text-2xl">{props.title}</h2>
					<ActionButton onclick={props.onClose} tabindex={-1} type="button">
						<XMark />
						<span class="sr-only">Close</span>
					</ActionButton>
				</div>
				<div class="min-h-0 p-4 sm:p-8 overflow-y-auto [overflow-wrap:anywhere]">
					{props.children}
				</div>
				<div class="px-4 py-3 sm:px-8 sm:py-6 flex flex-wrap justify-end items-center gap-2 sm:gap-6 shrink-0">
					<ButtonGhost onclick={props.onClose} type="button">
						CANCEL
					</ButtonGhost>
					<ButtonSolid type="submit">
						{props.confirmLabel ?? "CONFIRM"}
					</ButtonSolid>
				</div>
			</form>
		</dialog>
	);
}
