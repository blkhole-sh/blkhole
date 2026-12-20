import { useNavigate } from "@solidjs/router";
import { createSignal, For, Show } from "solid-js";
import OSIcon from "~/components/icons/OSIcon";
import ActionButton from "~/components/ui/ActionButton";
import Tag from "~/components/ui/Tag";
import { deleteDevice } from "~/lib/api";
import type { Device } from "~/lib/model";
import DeleteModal from "../modal/DeleteModal";
import DeviceSetupModal from "../modal/DeviceSetupModal";

interface Props {
	device: Device;
	first?: boolean;
	onEdit: (device: Device) => void;
	onDeleted: () => void;
}

export default function DeviceTile(props: Props) {
	const navigate = useNavigate();
	const [setupDeviceOpen, setSetupDeviceOpen] = createSignal(false);
	const [deleteOpen, setDeleteOpen] = createSignal(false);
	const lastQueryAt = () => {
		if (!props.device.lastQueryAt) return "No queries";
		const seconds = Math.max(
			0,
			Math.floor(
				(Date.now() - new Date(props.device.lastQueryAt).getTime()) / 1000,
			),
		);
		if (seconds < 60) return "Just now";
		const minutes = Math.floor(seconds / 60);
		if (minutes < 60) return `${minutes}m ago`;
		const hours = Math.floor(minutes / 60);
		if (hours < 24) return `${hours}h ago`;
		return `${Math.floor(hours / 24)}d ago`;
	};

	return (
		<div
			id={`device-${props.device.id}`}
			class={[
				"py-5 grid grid-cols-1 gap-3 xl:col-span-full xl:grid-cols-subgrid xl:items-center xl:gap-x-8",
				{ "pt-0": props.first },
			]}
		>
			<div class="min-w-0 min-h-6.5 flex items-center gap-4">
				<OSIcon os={props.device.os} class="shrink-0" />
				<p class="wrap-anywhere font-medium tracking-wider xl:min-w-44">
					{props.device.name}
				</p>
			</div>
			<p
				class="whitespace-nowrap text-sm text-zinc-500"
				title={
					props.device.lastQueryAt
						? new Date(props.device.lastQueryAt).toLocaleString()
						: undefined
				}
			>
				{lastQueryAt()}
			</p>
			<div class="min-w-0 flex flex-wrap gap-2 wrap-anywhere xl:ml-30 xl:pl-1">
				<Show
					when={props.device.scheduleNames.length > 0}
					fallback={<p class="text-zinc-500">—</p>}
				>
					<For each={props.device.scheduleNames} keyed={false}>
						{(name, i) => (
							<Tag
								onclick={() =>
									navigate(`/schedules#schedule-${props.device.scheduleIds[i]}`)
								}
							>
								{name()}
							</Tag>
						)}
					</For>
				</Show>
			</div>
			<div class="flex flex-wrap gap-6 xl:justify-end">
				<ActionButton onclick={() => setSetupDeviceOpen(true)}>
					SETUP
				</ActionButton>
				<ActionButton onclick={() => props.onEdit(props.device)}>
					EDIT
				</ActionButton>
				<ActionButton onclick={() => setDeleteOpen(true)}>DELETE</ActionButton>
			</div>
			<DeviceSetupModal
				open={setupDeviceOpen()}
				device={props.device}
				onClose={() => setSetupDeviceOpen(false)}
			/>
			<DeleteModal
				open={deleteOpen()}
				name={props.device.name}
				onClose={() => setDeleteOpen(false)}
				onConfirm={async () => {
					await deleteDevice(props.device.id);
					setDeleteOpen(false);
					props.onDeleted();
				}}
			/>
		</div>
	);
}
