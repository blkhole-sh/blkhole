import type { JSX } from "@solidjs/web";
import {
	children,
	createEffect,
	createSignal,
	type ParentProps,
	Show,
} from "solid-js";
import XMark from "../icons/XMark";
import ActionButton from "../ui/ActionButton";
import ButtonGhost from "../ui/ButtonGhost";
import ButtonSolid from "../ui/ButtonSolid";

function Step(props: ParentProps) {
	return <>{props.children}</>;
}

interface Props extends ParentProps {
	title: string;
	emptyMessage: string;
	error?: string;
	open: boolean;
	onClose: () => void;
	onConfirm: () => void;
	onBeforeNext?: (step: number) => boolean | Promise<boolean>;
}

function MultiStepModal(props: Props) {
	let ref!: HTMLDialogElement;
	const [step, setStep] = createSignal(0);
	const resolved = children(() => props.children);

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
			if (!open) setStep(0);
		},
	);

	const steps = () => (resolved.toArray() as JSX.Element[]).filter(Boolean);
	const isFirst = () => step() === 0;
	const isLast = () => step() === steps().length - 1;

	const handleSubmit = async (e: Event) => {
		e.preventDefault();
		if (!steps().length || (await props.onBeforeNext?.(step())) === false)
			return;
		if (isLast()) props.onConfirm();
		else setStep((s) => s + 1);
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
					<div class="flex flex-col gap-1">
						<Show when={steps().length > 1}>
							<p class="text-xs text-zinc-400 tracking-wider">
								STEP {step() + 1} OF {steps().length}
							</p>
						</Show>
						<h2 class="font-display text-2xl">{props.title}</h2>
					</div>
					<ActionButton onclick={props.onClose} tabindex={-1} type="button">
						<XMark />
						<span class="sr-only">Close</span>
					</ActionButton>
				</div>
				<div class="min-h-0 p-4 sm:p-8 overflow-y-auto [overflow-wrap:anywhere]">
					{steps()[step()] ?? (
						<p class="text-sm text-zinc-500">{props.emptyMessage}</p>
					)}
					<Show when={props.error}>
						<p role="alert" class="text-xs text-red-700 mt-2">
							{props.error}
						</p>
					</Show>
				</div>
				<div class="px-4 py-3 sm:px-8 sm:py-6 flex flex-wrap justify-end items-center gap-2 sm:gap-6 shrink-0">
					<Show when={isFirst()}>
						<ButtonGhost onclick={props.onClose} type="button">
							{steps().length ? "CANCEL" : "CLOSE"}
						</ButtonGhost>
					</Show>
					<Show when={!isFirst()}>
						<ButtonGhost onclick={() => setStep((s) => s - 1)} type="button">
							BACK
						</ButtonGhost>
					</Show>
					<Show when={steps().length > 0}>
						<ButtonSolid type="submit">
							{isLast() ? "CONFIRM" : "NEXT"}
						</ButtonSolid>
					</Show>
				</div>
			</form>
		</dialog>
	);
}

MultiStepModal.Step = Step;

export default MultiStepModal;
