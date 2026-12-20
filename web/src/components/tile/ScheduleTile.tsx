import { useNavigate } from "@solidjs/router";
import { createEffect, createSignal, For, Show } from "solid-js";
import DeleteModal from "~/components/modal/DeleteModal";
import ActionButton from "~/components/ui/ActionButton";
import Switch from "~/components/ui/Switch";
import Tag from "~/components/ui/Tag";
import { deleteSchedule, updateSchedule } from "~/lib/api";
import type { Schedule } from "~/lib/model";
import { formatTime, isAllDay } from "~/lib/utils";

interface Props {
	schedule: Schedule;
	first?: boolean;
	onEdit: (schedule: Schedule) => void;
	onDeleted: () => void;
	onUpdated: () => void;
}

const days = [
	{ label: "M", key: "monday" },
	{ label: "T", key: "tuesday" },
	{ label: "W", key: "wednesday" },
	{ label: "T", key: "thursday" },
	{ label: "F", key: "friday" },
	{ label: "S", key: "saturday" },
	{ label: "S", key: "sunday" },
] as const;

export default function ScheduleTile(props: Props) {
	const navigate = useNavigate();
	const [deleteOpen, setDeleteOpen] = createSignal(false);

	const [optimisticActive, setOptimisticActive] = createSignal<
		boolean | undefined
	>();

	const active = () => optimisticActive() ?? props.schedule.active;

	createEffect(
		() => ({ actual: props.schedule.active, optimistic: optimisticActive() }),
		({ actual, optimistic }) => {
			if (optimistic !== undefined && actual === optimistic) {
				setOptimisticActive(undefined);
			}
		},
	);

	const handleToggleActive = async () => {
		const next = !active();
		setOptimisticActive(next);
		try {
			const days = {
				monday: props.schedule.monday,
				tuesday: props.schedule.tuesday,
				wednesday: props.schedule.wednesday,
				thursday: props.schedule.thursday,
				friday: props.schedule.friday,
				saturday: props.schedule.saturday,
				sunday: props.schedule.sunday,
			};
			await updateSchedule(
				props.schedule.id,
				props.schedule.name,
				props.schedule.startTime,
				props.schedule.endTime,
				next,
				days,
				props.schedule.listIds,
				props.schedule.deviceIds,
			);
			props.onUpdated();
		} catch {
			setOptimisticActive(undefined);
		}
	};

	return (
		<div
			id={`schedule-${props.schedule.id}`}
			class={[
				"py-5 grid grid-cols-[auto_minmax(0,1fr)] items-center gap-3 xl:flex xl:gap-6",
				{ "opacity-50": !active(), "pt-0": props.first },
			]}
		>
			<Switch checked={active()} onChange={handleToggleActive} />
			<p class="min-w-0 wrap-anywhere font-medium tracking-wider xl:w-28 xl:shrink-0 xl:truncate">
				{props.schedule.name}
			</p>
			<div class="col-span-full flex flex-wrap items-center gap-x-6 gap-y-2 xl:shrink-0 xl:gap-8">
				<p class="text-sm text-zinc-500 whitespace-nowrap xl:min-w-24">
					{isAllDay(props.schedule.startTime, props.schedule.endTime)
						? "All Day"
						: `${formatTime(props.schedule.startTime)} – ${formatTime(props.schedule.endTime)}`}
				</p>
				<div class="flex gap-1.5 text-sm tracking-wider text-zinc-300 xl:w-36">
					<For each={days}>
						{({ label, key }) => (
							<span
								class={[
									"w-3.5 text-center",
									{ "text-black": props.schedule[key] },
								]}
							>
								{label}
							</span>
						)}
					</For>
				</div>
			</div>
			<div class="col-span-full min-w-0 flex flex-wrap gap-2 wrap-anywhere xl:ml-8 xl:flex-1">
				<For each={props.schedule.deviceNames} keyed={false}>
					{(name, i) => (
						<Tag
							onclick={() =>
								navigate(`/devices#device-${props.schedule.deviceIds[i]}`)
							}
						>
							{name()}
						</Tag>
					)}
				</For>
				<For each={props.schedule.listNames} keyed={false}>
					{(name, i) => (
						<Tag
							onclick={() =>
								navigate(`/lists#list-${props.schedule.listIds[i]}`)
							}
						>
							{name()}
						</Tag>
					)}
				</For>
				<Show
					when={
						props.schedule.deviceNames.length === 0 &&
						props.schedule.listNames.length === 0
					}
				>
					<p class="text-zinc-500">—</p>
				</Show>
			</div>
			<div class="col-span-full flex flex-wrap gap-6 xl:w-36 xl:shrink-0 xl:justify-end">
				<ActionButton onclick={() => props.onEdit(props.schedule)}>
					EDIT
				</ActionButton>
				<Show when={!props.schedule.isDefault}>
					<ActionButton onclick={() => setDeleteOpen(true)}>
						DELETE
					</ActionButton>
				</Show>
			</div>
			<DeleteModal
				open={deleteOpen()}
				name={props.schedule.name}
				onClose={() => setDeleteOpen(false)}
				onConfirm={async () => {
					await deleteSchedule(props.schedule.id);
					setDeleteOpen(false);
					props.onDeleted();
				}}
			/>
		</div>
	);
}
