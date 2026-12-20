import { useLocation } from "@solidjs/router";
import { createEffect, createSignal, For, onSettled } from "solid-js";
import { useAuth } from "~/context/AuthContext";
import XMark from "../icons/XMark";
import ActionButton from "../ui/ActionButton";
import Logo from "../ui/Logo";

const routes = [
	{ href: "/", label: "DASHBOARD" },
	{ href: "/devices", label: "DEVICES" },
	{ href: "/lists", label: "BLOCKLISTS" },
	{ href: "/schedules", label: "SCHEDULES" },
	{ href: "/settings", label: "SETTINGS" },
];

function Navigation(props: { onNavigate?: () => void }) {
	const auth = useAuth();
	const location = useLocation();
	return (
		<>
			<nav aria-label="Primary" class="py-6 md:pt-12">
				<ul class="flex flex-col text-sm font-medium tracking-wider">
					<For each={routes}>
						{(route, index) => (
							<li>
								<a
									href={route.href}
									aria-current={
										location.pathname === route.href ? "page" : undefined
									}
									onClick={props.onNavigate}
									class={[
										"block py-3 pr-6 pl-5.5 lg:pr-8 lg:pl-7.5 md:py-2.5 border-l-2",
										{
											"md:pt-0": index() === 0,
											"border-black text-black":
												location.pathname === route.href,
											"border-transparent text-zinc-700 hover:text-black":
												location.pathname !== route.href,
										},
									]}
								>
									{route.label}
								</a>
							</li>
						)}
					</For>
				</ul>
			</nav>
			<div class="mt-auto px-6 pb-6 lg:px-8 lg:pb-8">
				<ActionButton onclick={auth.logout}>SIGN OUT</ActionButton>
			</div>
		</>
	);
}

export default function Sidebar() {
	const location = useLocation();
	const [open, setOpen] = createSignal(false);
	let drawer!: HTMLDialogElement;
	let trigger!: HTMLButtonElement;
	const close = () => drawer.close();
	createEffect(
		() => [location.pathname, location.search, location.hash],
		close,
		{ defer: true },
	);
	onSettled(() => {
		const desktop = window.matchMedia("(min-width: 48rem)");
		const resize = () => {
			if (desktop.matches) close();
		};
		desktop.addEventListener("change", resize);
		return () => desktop.removeEventListener("change", resize);
	});

	return (
		<>
			<div class="sticky top-0 z-20 h-14 px-4 flex flex-shrink-0 items-center justify-between border-b border-zinc-200 bg-white md:hidden">
				<a href="/" class="text-black">
					<Logo class="h-5" />
				</a>
				<button
					ref={trigger}
					type="button"
					class="-mr-2 size-11 grid place-items-center"
					aria-label="Open navigation"
					aria-haspopup="dialog"
					aria-controls="navigation-drawer"
					aria-expanded={open() ? "true" : "false"}
					onClick={() => {
						drawer.showModal();
						setOpen(true);
					}}
				>
					<svg
						class="size-5"
						viewBox="0 0 24 24"
						fill="none"
						stroke="currentColor"
						stroke-width="1.5"
						aria-hidden="true"
					>
						<path d="M3 6h18M3 12h18M3 18h18" />
					</svg>
				</button>
			</div>
			<dialog
				ref={drawer}
				id="navigation-drawer"
				aria-label="Navigation menu"
				class="fixed inset-y-0 left-0 right-auto m-0 h-dvh max-h-none w-64 max-w-[85vw] bg-white backdrop:bg-black/30"
				onClick={(event) => {
					if (event.target === drawer) close();
				}}
				onKeyDown={(event) => {
					if (event.key !== "Tab") return;
					const links = drawer.querySelectorAll<HTMLElement>("button, a[href]");
					const first = links[0];
					const last = links[links.length - 1];
					if (event.target === (event.shiftKey ? first : last)) {
						event.preventDefault();
						(event.shiftKey ? last : first)?.focus();
					}
				}}
				onClose={() => {
					setOpen(false);
					if (trigger.offsetWidth) trigger.focus({ preventScroll: true });
				}}
			>
				<div class="flex h-full flex-col overflow-y-auto overscroll-contain">
					<div class="flex h-14 shrink-0 items-center justify-between border-b border-zinc-200 px-6">
						<Logo class="h-5" />
						<button
							type="button"
							aria-label="Close navigation"
							class="-mr-2 size-11 grid place-items-center"
							onClick={close}
						>
							<XMark />
						</button>
					</div>
					<Navigation onNavigate={close} />
				</div>
			</dialog>
			<aside class="hidden md:sticky md:top-0 md:flex md:h-dvh md:w-44 lg:w-60 flex-shrink-0 flex-col overflow-y-auto border-r border-zinc-200 bg-white">
				<div class="h-16 px-6 lg:px-8 flex-shrink-0 flex items-center border-b border-zinc-200">
					<a href="/" class="text-black">
						<Logo class="h-5" />
					</a>
				</div>
				<Navigation />
			</aside>
		</>
	);
}
