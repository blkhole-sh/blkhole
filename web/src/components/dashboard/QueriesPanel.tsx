import { createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import type { QueryStats } from "~/lib/model";

interface Props {
	stats: QueryStats | undefined;
	timezone: string;
	range?: "24h" | "7d" | "30d";
	tickCount?: number; // number of x-axis ticks, default 4
}

// X-axis label formats per range: time of day for 24h, weekday plus time
// for 7d, calendar date for 30d.
const labelFormats: Record<string, Intl.DateTimeFormatOptions> = {
	"24h": { hour: "2-digit", minute: "2-digit" },
	"7d": { weekday: "short", hour: "2-digit", minute: "2-digit" },
	"30d": { month: "short", day: "numeric" },
};

const TICK_FONT = "12px system-ui";
const TOP_PAD = 8;
const BOTTOM_PAD = 24;

function niceMax(value: number): { max: number; ticks: number[] } {
	if (value <= 0) return { max: 1, ticks: [0, 1] };
	const rawStep = value / 4;
	const mag = 10 ** Math.floor(Math.log10(rawStep));
	const norm = rawStep / mag;
	const step = (norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 5 ? 5 : 10) * mag;
	const count = Math.max(1, Math.ceil(value / step));
	const ticks: number[] = [];
	for (let i = 0; i <= count; i++) {
		ticks.push(Math.round(i * step * 1e6) / 1e6);
	}
	return { max: ticks[ticks.length - 1] ?? value, ticks };
}

export default function QueriesPanel(props: Props) {
	// Build a map keyed by timestamp so every point carries both series values
	// as concrete numbers. Series that have no point at a given second default
	// to 0 — never undefined, so the chart renderer never produces NaN.
	const data = createMemo(() => {
		if (!props.stats) return [];

		const byTimestamp = new Map<
			number,
			{ timestamp: number; total: number; blocked: number }
		>();

		for (const p of props.stats.qps ?? []) {
			const ts = new Date(p.timestamp).getTime();
			const row = byTimestamp.get(ts) ?? {
				timestamp: ts,
				total: 0,
				blocked: 0,
			};
			row.total = p.count;
			byTimestamp.set(ts, row);
		}

		for (const p of props.stats.blockedQps ?? []) {
			const ts = new Date(p.timestamp).getTime();
			const row = byTimestamp.get(ts) ?? {
				timestamp: ts,
				total: 0,
				blocked: 0,
			};
			row.blocked = p.count;
			byTimestamp.set(ts, row);
		}

		return [...byTimestamp.values()].sort((a, b) => a.timestamp - b.timestamp);
	});

	const formatter = createMemo(
		() =>
			new Intl.DateTimeFormat(undefined, {
				...labelFormats[props.range ?? "24h"],
				timeZone: props.timezone,
				// Keep the two occurrences of an hour distinguishable when clocks go back.
				...(props.range === "30d" ? {} : { timeZoneName: "shortOffset" }),
			}),
	);

	const hasData = () =>
		data().some((point) => (point.total ?? 0) > 0 || (point.blocked ?? 0) > 0);

	const ticks = createMemo(() => {
		const d = data();
		const count = props.tickCount ?? 4;
		if (d.length === 0 || count <= 0) return [];

		const first = d[0];
		if (!first) return [];
		const tickCount = Math.min(count, d.length);
		if (tickCount === 1) return [{ index: 0, timestamp: first.timestamp }];

		const result: { index: number; timestamp: number }[] = [];
		for (let i = 0; i < tickCount; i++) {
			const idx = Math.floor((i * (d.length - 1)) / (tickCount - 1));
			const point = d[idx];
			if (point) result.push({ index: idx, timestamp: point.timestamp });
		}
		return result;
	});

	const measure = document.createElement("canvas").getContext("2d");
	const measureText = (text: string) => {
		if (!measure) return text.length * 7;
		measure.font = TICK_FONT;
		return measure.measureText(text).width;
	};

	const widest = createMemo(() =>
		Math.max(
			0,
			...ticks().map((t) => measureText(formatter().format(t.timestamp))),
		),
	);

	const yScale = createMemo(() => {
		const peak = Math.max(
			0,
			...data().map((point) => Math.max(point.total, point.blocked)),
		);
		return niceMax(peak);
	});

	const yLabelWidth = createMemo(
		() =>
			Math.ceil(
				Math.max(
					0,
					...yScale().ticks.map((v) => measureText(v.toLocaleString())),
				),
			) + 10,
	);

	const [size, setSize] = createSignal({ width: 0, height: 0 });
	const observeContainer = (el: HTMLDivElement) => {
		const update = (w: number, h: number) => {
			if (w > 0 && h > 0) setSize({ width: w, height: h });
		};
		update(el.clientWidth, el.clientHeight);
		const observer = new ResizeObserver(([entry]) => {
			if (!entry) return;
			update(entry.contentRect.width, entry.contentRect.height);
		});
		observer.observe(el);
		onCleanup(() => observer.disconnect());
	};

	const halfLabel = () => Math.ceil(widest() / 2) + 4;
	const leftInset = () => Math.max(yLabelWidth(), halfLabel());
	const rightInset = () => halfLabel();
	const plotWidth = () =>
		Math.max(1, size().width - leftInset() - rightInset());
	const plotHeight = () => Math.max(1, size().height - TOP_PAD - BOTTOM_PAD);

	const xForIndex = (index: number) => {
		const len = data().length;
		if (len <= 1) return leftInset() + plotWidth() / 2;
		return leftInset() + (index / (len - 1)) * plotWidth();
	};

	const yForValue = (value: number) => {
		const max = yScale().max;
		if (max <= 0) return TOP_PAD + plotHeight();
		return TOP_PAD + plotHeight() - (value / max) * plotHeight();
	};

	const visibleTicks = createMemo(() => {
		const all = ticks();
		if (all.length <= 2) return all;
		const len = data().length - 1;
		if (len <= 0) return all;
		let minGap = Number.POSITIVE_INFINITY;
		for (let i = 0; i < all.length - 1; i++) {
			const a = all[i];
			const b = all[i + 1];
			if (a && b) {
				minGap = Math.min(minGap, ((b.index - a.index) / len) * plotWidth());
			}
		}
		if (minGap >= widest() + 8) return all;
		const first = all[0];
		const last = all[all.length - 1];
		return first && last ? [first, last] : all;
	});

	const linePoints = (field: "total" | "blocked") =>
		data()
			.map((point, index) => `${xForIndex(index)},${yForValue(point[field])}`)
			.join(" ");

	return (
		<div class="pt-8 h-full flex flex-col">
			<div class="flex flex-wrap items-center gap-x-4 gap-y-2 pb-4">
				<p class="font-medium text-zinc-700 text-sm tracking-wider flex-auto">
					QUERIES PER SECOND
				</p>
				<Show when={hasData()}>
					<div class="flex flex-row items-center gap-6">
						<div class="flex flex-row items-center gap-2">
							<svg width="20" height="10" aria-hidden="true">
								<line
									x1="0"
									y1="5"
									x2="20"
									y2="5"
									stroke="black"
									stroke-width="2"
								/>
							</svg>
							<span class="text-zinc-400 text-xs tracking-wider">TOTAL</span>
						</div>
						<div class="flex flex-row items-center gap-2">
							<svg width="20" height="10" aria-hidden="true">
								<line
									x1="0"
									y1="5"
									x2="20"
									y2="5"
									stroke="#a1a1aa"
									stroke-width="2"
									stroke-dasharray="4 3"
								/>
							</svg>
							<span class="text-zinc-400 text-xs tracking-wider">BLOCKED</span>
						</div>
					</div>
				</Show>
			</div>
			<div ref={observeContainer} class="min-h-0 min-w-0 flex-1">
				<Show
					when={hasData()}
					fallback={
						<div class="flex items-center justify-center h-full">
							<p class="text-zinc-400 text-sm">No queries recorded</p>
						</div>
					}
				>
					<Show when={size().width > 0 && size().height > 0}>
						<svg
							role="img"
							aria-label="Queries per second"
							width={size().width}
							height={size().height}
							class="block size-full overflow-visible"
						>
							<For each={yScale().ticks}>
								{(value) => (
									<text
										x={leftInset() - 8}
										y={yForValue(value) + 4}
										text-anchor="end"
										class="fill-zinc-400 text-xs"
									>
										{value.toLocaleString()}
									</text>
								)}
							</For>
							<line
								x1={leftInset()}
								y1={TOP_PAD + plotHeight()}
								x2={leftInset() + plotWidth()}
								y2={TOP_PAD + plotHeight()}
								class="stroke-zinc-200"
							/>
							<For each={visibleTicks()}>
								{(tick) => (
									<text
										x={xForIndex(tick.index)}
										y={size().height - 6}
										text-anchor="middle"
										style={{ font: TICK_FONT }}
										class="fill-zinc-400"
									>
										{formatter().format(tick.timestamp)}
									</text>
								)}
							</For>
							<polyline
								fill="none"
								stroke-width={2}
								class="stroke-black"
								points={linePoints("total")}
							/>
							<polyline
								fill="none"
								stroke-width={2}
								stroke-dasharray="4 3"
								class="stroke-zinc-400"
								points={linePoints("blocked")}
							/>
						</svg>
					</Show>
				</Show>
			</div>
		</div>
	);
}
