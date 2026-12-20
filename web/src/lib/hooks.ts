import { useLocation } from "@solidjs/router";
import { createEffect, createMemo, createSignal } from "solid-js";

export interface QueryState<T> {
	(): T | undefined;
	readonly loading: boolean;
	readonly ready: boolean;
	readonly error: unknown;
	readonly latest: T | undefined;
	refetch: () => void;
	mutate: (value: T | undefined) => void;
}

export function createQuery<T>(fetcher: () => Promise<T>): QueryState<T>;
export function createQuery<S, T>(
	source: () => S | false | null | undefined,
	fetcher: (source: S) => Promise<T>,
): QueryState<T>;
export function createQuery<S, T>(
	sourceOrFetcher: (() => S | false | null | undefined) | (() => Promise<T>),
	maybeFetcher?: (source: S) => Promise<T>,
): QueryState<T> {
	const hasSource = maybeFetcher !== undefined;
	const source = hasSource
		? (sourceOrFetcher as () => S | false | null | undefined)
		: () => true as unknown as S;
	const fetcher = hasSource
		? maybeFetcher
		: () => (sourceOrFetcher as () => Promise<T>)();

	const [data, setData] = createSignal<T | undefined>(undefined);
	const [loading, setLoading] = createSignal(false);
	const [ready, setReady] = createSignal(false);
	const [error, setError] = createSignal<unknown>(undefined);
	const [version, setVersion] = createSignal(0);

	const memoSource = createMemo(source);

	createEffect(
		() => ({ source: memoSource(), version: version() }),
		({ source: current }) => {
			if (current === false || current === null || current === undefined) {
				setLoading(false);
				return;
			}
			let cancelled = false;
			setLoading(true);
			setError(undefined);
			Promise.resolve()
				.then(() => fetcher(current))
				.then(
					(value) => {
						if (cancelled) return;
						setData(() => value);
						setReady(true);
						setLoading(false);
					},
					(err: unknown) => {
						if (cancelled) return;
						setError(() => err);
						setLoading(false);
					},
				);
			return () => {
				cancelled = true;
			};
		},
	);

	const read = (() => data()) as QueryState<T>;
	Object.defineProperties(read, {
		loading: { get: () => loading() },
		ready: { get: () => ready() },
		error: { get: () => error() },
		latest: { get: () => data() },
		refetch: { value: () => setVersion((v) => v + 1) },
		mutate: {
			value: (value: T | undefined) => {
				setData(() => value);
				setReady(true);
				setError(undefined);
			},
		},
	});
	return read;
}

export function useScrollToHash(ready: () => boolean) {
	const location = useLocation();
	let handledId: string | undefined;
	createEffect(
		() => ({ id: location.hash.slice(1), isReady: ready() }),
		({ id, isReady }) => {
			if (id === handledId) return;
			handledId = undefined;
			if (!id || !isReady) return;
			const frame = requestAnimationFrame(() => {
				const target = document.getElementById(id);
				if (!target) return;
				target.scrollIntoView({ behavior: "smooth", block: "center" });
				handledId = id;
			});
			return () => cancelAnimationFrame(frame);
		},
	);
}
