import {
	batch,
	createMemo,
	createResource,
	createSignal,
	For,
	onCleanup,
	onMount,
	type ResourceReturn,
	Show,
	untrack,
} from "solid-js";
import ActivityPanel from "~/components/dashboard/ActivityPanel";
import DashboardSidebar from "~/components/dashboard/DashboardSidebar";
import DomainsPanel from "~/components/dashboard/DomainsPanel";
import QueriesPanel from "~/components/dashboard/QueriesPanel";
import QueryLogPanel from "~/components/dashboard/QueryLogPanel";
import StatsPanel from "~/components/dashboard/StatsPanel";
import ChevronDown from "~/components/icons/ChevronDown";
import PageShell from "~/components/layout/PageShell";
import ExportQueriesModal from "~/components/modal/ExportQueriesModal";
import { useAuth } from "~/context/AuthContext";
import {
	getDevices,
	getLists,
	getQueryLogs,
	getQueryStats,
	getSchedules,
} from "~/lib/api";

type TimeRange = "24h" | "7d" | "30d";
const LOG_PAGE_SIZE = 8;

// Keep the last successful response mounted only for the filters it belongs to.
function panelData<T>(
	[resource, { refetch }]: ResourceReturn<T>,
	key = () => "",
) {
	const snapshot = createMemo<{ key: string; data: T } | undefined>(
		(previous) =>
			resource.state === "ready"
				? { key: untrack(key), data: resource.latest }
				: previous,
	);
	return {
		data: () => {
			const last = snapshot();
			return last?.key === key() ? last.data : undefined;
		},
		failed: () => !!resource.error,
		retry: () => {
			if (resource.error) void refetch();
		},
	};
}

export default function Dashboard() {
	const auth = useAuth();
	const timezone = createMemo(() => {
		try {
			// An older browser may not know a recently added IANA location.
			return new Intl.DateTimeFormat(undefined, {
				timeZone: auth.user()?.timezone || "UTC",
			}).resolvedOptions().timeZone;
		} catch {
			return "UTC";
		}
	});
	const [tick, setTick] = createSignal(Date.now());
	const [range, setRange] = createSignal<TimeRange>("24h");
	const [deviceId, setDeviceId] = createSignal("");
	const [logPage, setLogPage] = createSignal(0);
	const [exportOpen, setExportOpen] = createSignal(false);
	const statsKey = () => `${range()}:${deviceId()}`;
	const stats = panelData(
		createResource(
			() => ({ tick: tick(), range: range(), deviceId: deviceId() }),
			(source) =>
				getQueryStats(
					source.range,
					source.deviceId ? Number(source.deviceId) : undefined,
				),
		),
		statsKey,
	);
	const schedules = panelData(
		createResource(
			() => Math.floor(tick() / 300_000),
			() => getSchedules(true),
		),
	);
	const devices = panelData(createResource(getDevices));
	const lists = panelData(createResource(getLists));
	const logs = panelData(
		createResource(
			() => ({
				tick: tick(),
				range: range(),
				deviceId: deviceId(),
				page: logPage(),
			}),
			(source) =>
				getQueryLogs({
					range: source.range,
					...(source.deviceId ? { deviceId: Number(source.deviceId) } : {}),
					limit: LOG_PAGE_SIZE,
					offset: source.page * LOG_PAGE_SIZE,
				}),
		),
		() => `${statsKey()}:${logPage()}`,
	);
	const panels = [stats, logs, schedules, devices, lists];
	const selectDevice = (id: string) =>
		batch(() => {
			setLogPage(0);
			setDeviceId(id);
		});
	const selectRange = (value: TimeRange) =>
		batch(() => {
			setLogPage(0);
			setRange(value);
		});

	onMount(() => {
		const id = setInterval(() => setTick(Date.now()), 10_000);
		onCleanup(() => clearInterval(id));
	});

	const formatDate = () => {
		return new Date().toLocaleDateString(undefined, {
			timeZone: timezone(),
			weekday: "long",
			year: "numeric",
			month: "long",
			day: "numeric",
		});
	};
	const description = () =>
		deviceId()
			? `One device in focus, last ${range() === "24h" ? "24 hours" : range() === "7d" ? "7 days" : "30 days"}.`
			: `Your DNS universe, observed on ${formatDate()}.`;

	return (
		<div class="min-w-0 flex flex-col lg:h-dvh lg:overflow-hidden">
			<PageShell
				title="Dashboard"
				description={description()}
				contentClass="p-0"
				actions={
					<div class="min-w-0 max-w-full flex items-center gap-4 xl:gap-8">
						<div class="relative min-w-0 max-w-48 flex items-center gap-1 text-sm font-medium tracking-wider text-zinc-700 hover:text-black">
							<span aria-hidden="true" class="truncate">
								{deviceId()
									? devices
											.data()
											?.find((device) => String(device.id) === deviceId())
											?.name.toUpperCase()
									: "ALL DEVICES"}
							</span>
							<ChevronDown class="size-4 flex-shrink-0 text-zinc-400 pointer-events-none" />
							<select
								aria-label="Device"
								value={deviceId()}
								onChange={(event) => selectDevice(event.currentTarget.value)}
								class="absolute inset-0 size-full opacity-0 cursor-pointer"
							>
								<option value="">ALL DEVICES</option>
								<For each={devices.data()}>
									{(device) => (
										<option value={String(device.id)}>
											{device.name.toUpperCase()}
										</option>
									)}
								</For>
							</select>
						</div>
						<div class="relative flex flex-shrink-0 items-center gap-1 text-sm font-medium tracking-wider text-zinc-700 hover:text-black">
							<span aria-hidden="true" class="whitespace-nowrap">
								{range() === "24h"
									? "24 HOURS"
									: range() === "7d"
										? "7 DAYS"
										: "30 DAYS"}
							</span>
							<ChevronDown class="size-4 flex-shrink-0 text-zinc-400 pointer-events-none" />
							<select
								aria-label="Range"
								value={range()}
								onChange={(event) =>
									selectRange(event.currentTarget.value as TimeRange)
								}
								class="absolute inset-0 size-full opacity-0 cursor-pointer"
							>
								<option value="24h">24 HOURS</option>
								<option value="7d">7 DAYS</option>
								<option value="30d">30 DAYS</option>
							</select>
						</div>
					</div>
				}
			>
				<Show when={panels.some((panel) => panel.failed())}>
					<p
						role="alert"
						class="px-4 sm:px-6 xl:px-12 py-3 text-sm text-red-700"
					>
						Some dashboard data could not be loaded.{" "}
						<button
							type="button"
							class="underline"
							onClick={() => {
								for (const panel of panels) panel.retry();
							}}
						>
							Try again
						</button>
					</p>
				</Show>
				<div class="flex flex-col lg:flex-1 lg:flex-row lg:min-h-0">
					<div class="p-4 sm:p-6 xl:p-12 min-w-0 flex flex-col lg:flex-1 lg:overflow-y-auto">
						<div class="pb-8 border-b border-zinc-200">
							<StatsPanel stats={stats.data()} />
						</div>
						<div class="h-72 sm:h-96 flex-shrink-0">
							<QueriesPanel
								stats={stats.data()}
								range={range()}
								timezone={timezone()}
							/>
						</div>
						<Show when={!deviceId()}>
							<ActivityPanel
								activity={stats.data()?.activity}
								onSelect={selectDevice}
							/>
						</Show>
						<DomainsPanel
							domains={stats.data()?.domains}
							showVerdict={!!deviceId()}
						/>
						<QueryLogPanel
							timezone={timezone()}
							logs={logs.data()}
							page={logPage()}
							pageSize={LOG_PAGE_SIZE}
							onPrevious={() => setLogPage((page) => Math.max(0, page - 1))}
							onNext={() => setLogPage((page) => page + 1)}
							onExport={() => setExportOpen(true)}
						/>
					</div>
					<div class="px-4 pb-4 sm:px-6 sm:pb-6 lg:p-0 lg:py-6 lg:pr-6 xl:py-12 xl:pr-12 lg:flex lg:flex-shrink-0 lg:overflow-y-auto">
						<DashboardSidebar
							devices={devices.data()}
							activity={stats.data()?.activity}
							schedules={schedules.data()}
							lists={lists.data()}
							selectedDeviceId={deviceId()}
						/>
					</div>
				</div>
				<ExportQueriesModal
					open={exportOpen()}
					devices={devices.data()}
					onClose={() => setExportOpen(false)}
				/>
			</PageShell>
		</div>
	);
}
