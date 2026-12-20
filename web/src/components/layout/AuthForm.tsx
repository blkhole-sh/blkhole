import type { JSX } from "@solidjs/web";
import type { ParentProps } from "solid-js";
import ButtonSolid from "~/components/ui/ButtonSolid";
import Logo from "~/components/ui/Logo";

interface Props extends ParentProps {
	onSubmit: (e: Event) => void;
	submitLabel: string;
	footer?: JSX.Element;
	busy?: boolean;
}

export default function AuthForm(props: Props) {
	return (
		<main class="min-h-dvh px-5 py-6 sm:p-0 flex items-center justify-center">
			<div class="w-full max-w-sm [overflow-wrap:anywhere]">
				<Logo class="h-12 sm:h-16 max-w-full block mx-auto" />
				<form onSubmit={props.onSubmit} class="mt-6">
					<fieldset disabled={props.busy} class="min-w-0 border-0 p-0 m-0">
						<div class="flex flex-col gap-6 py-8 sm:gap-8 sm:py-16 tracking-wider">
							{props.children}
						</div>
						<ButtonSolid
							type="submit"
							class="w-full my-1 py-4 text-base tracking-wider"
						>
							{props.submitLabel}
						</ButtonSolid>
					</fieldset>
					{props.footer && (
						<div class="sm:h-16 text-center flex flex-col gap-2 mt-4 text-sm text-zinc-500 items-center">
							{props.footer}
						</div>
					)}
				</form>
			</div>
		</main>
	);
}
