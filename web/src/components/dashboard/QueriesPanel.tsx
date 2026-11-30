import { Axis, AxisLabel, AxisLine, Chart, Line } from "solid-charts";
import { createMemo, createSignal, onCleanup, Show } from "solid-js";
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

	// Generate parameterized x-axis ticks without rounding
	const getXAxisTicks = (count: number = 4) => {
		const d = data();
		if (d.length === 0 || count <= 0) return [];

		const first = d[0];
		if (!first) return [];
		const tickCount = Math.min(count, d.length);
		if (tickCount === 1) return [first.timestamp];

		const ticks: number[] = [];
		for (let i = 0; i < tickCount; i++) {
			const idx = Math.floor((i * (d.length - 1)) / (tickCount - 1));
			const point = d[idx];
			if (point) ticks.push(point.timestamp);
		}

		return ticks;
	};

	const ticks = createMemo(() => getXAxisTicks(props.tickCount ?? 4));
	// solid-charts estimates tick widths from Latin letters. Measure the actual
	// localized labels instead so even wide weekdays and offsets fit the SVG.
	const tickFont = "12px system-ui";
	const measure = document.createElement("canvas").getContext("2d");
	const widest = createMemo(() => {
		if (!measure) return 0;
		measure.font = tickFont;
		return Math.max(
			0,
			...ticks().map((t) => measure.measureText(formatter().format(t)).width),
		);
	});
	const inset = () => Math.ceil(widest() / 2) + 2;
	const [plotWidth, setPlotWidth] = createSignal(0);
	const observeWidth = (line: SVGLineElement) => {
		const observer = new ResizeObserver(([entry]) =>
			setPlotWidth(entry?.contentRect.width ?? 0),
		);
		observer.observe(line);
		onCleanup(() => observer.disconnect());
	};
	const visibleTicks = createMemo(() => {
		const all = ticks();
		if (all.length <= 2) return all;
		// The categorical axis spaces samples evenly; selected indexes round down.
		const steps = data().length - 1;
		const closestGap =
			(plotWidth() * Math.floor(steps / (all.length - 1))) / steps;
		return closestGap >= widest() + 8 ? all : [all[0], all[all.length - 1]];
	});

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
			<div class="min-h-0 min-w-0 flex-1">
				<Show
					when={hasData()}
					fallback={
						<div class="flex items-center justify-center h-full">
							<p class="text-zinc-400 text-sm">No queries recorded</p>
						</div>
					}
				>
					<Chart data={data()} inset={{ left: inset(), right: inset() }}>
						<Axis axis="y" position="left">
							<AxisLabel class="text-zinc-400 text-xs" />
						</Axis>
						<Axis
							axis="x"
							position="bottom"
							dataKey="timestamp"
							tickValues={visibleTicks()}
						>
							<AxisLabel
								interval={1}
								format={(timestamp) => formatter().format(timestamp)}
								style={{ font: tickFont }}
								class="text-zinc-400"
							/>
							<AxisLine ref={observeWidth} class="stroke-zinc-200" />
						</Axis>
						<Line dataKey="total" stroke-width={2} class="stroke-black" />
						<Line
							dataKey="blocked"
							stroke-width={2}
							class="stroke-zinc-400"
							stroke-dasharray="4 3"
						/>
					</Chart>
				</Show>
			</div>
		</div>
	);
}
