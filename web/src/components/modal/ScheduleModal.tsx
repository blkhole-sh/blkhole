import type { JSX } from "@solidjs/web";
import { createEffect, createSignal, For } from "solid-js";
import {
	createSchedule,
	getDevices,
	getLists,
	updateSchedule,
} from "~/lib/api";
import { createQuery } from "~/lib/hooks";
import type { Schedule } from "~/lib/model";
import { required, scheduleTime } from "~/lib/validate";
import CheckboxInput from "../form/CheckboxInput";
import DaysInput, { type Days } from "../form/DaysInput";
import TextInput from "../form/TextInput";
import TimeInput from "../form/TimeInput";
import Android from "../icons/Android";
import Apple from "../icons/Apple";
import Linux from "../icons/Linux";
import Windows from "../icons/Windows";
import MultiStepModal from "./MultiStepModal";

function osIcon(os: string): JSX.Element {
	const lower = os.toLowerCase();
	if (lower.includes("ios") || lower.includes("macos") || lower.includes("mac"))
		return <Apple class="size-5" />;
	if (lower.includes("android")) return <Android class="size-5" />;
	if (lower.includes("linux")) return <Linux class="size-5" />;
	if (lower.includes("windows")) return <Windows class="size-5" />;
	return null;
}

interface Props {
	open: boolean;
	schedule?: Schedule | null;
	onClose: () => void;
	onSaved: () => void;
}

const DEFAULT_DAYS = {
	monday: true,
	tuesday: true,
	wednesday: true,
	thursday: true,
	friday: true,
	saturday: false,
	sunday: false,
};

export default function ScheduleModal(props: Props) {
	const devices = createQuery(getDevices);
	const lists = createQuery(getLists);
	const [name, setName] = createSignal("");
	const [startTime, setStartTime] = createSignal("08:00");
	const [endTime, setEndTime] = createSignal("17:00");
	const [days, setDays] = createSignal<Days>({ ...DEFAULT_DAYS });
	const [listIds, setListIds] = createSignal<number[]>([]);
	const [deviceIds, setDeviceIds] = createSignal<number[]>([]);
	const [step1Submitted, setStep1Submitted] = createSignal(false);
	const [daysError, setDaysError] = createSignal("");
	const [listsError, setListsError] = createSignal("");
	const [devicesError, setDevicesError] = createSignal("");
	const [error, setError] = createSignal("");

	const isEditMode = () => !!props.schedule;
	const title = () => (isEditMode() ? "Edit Schedule" : "Create Schedule");

	// Pre-fill form when opening in edit mode
	createEffect(
		() => ({
			open: props.open,
			schedule: props.schedule,
			devices: devices(),
			lists: lists(),
		}),
		({ open, schedule, devices: devs, lists: ls }) => {
			if (schedule && open && devs && ls) {
				setName(schedule.name);
				setStartTime(schedule.startTime);
				setEndTime(schedule.endTime);
				setDays({
					monday: schedule.monday,
					tuesday: schedule.tuesday,
					wednesday: schedule.wednesday,
					thursday: schedule.thursday,
					friday: schedule.friday,
					saturday: schedule.saturday,
					sunday: schedule.sunday,
				});
				setListIds(schedule.listIds);
				setDeviceIds(schedule.deviceIds);
			} else if (!open) {
				// Reset when modal closes
				setName("");
				setStartTime("08:00");
				setEndTime("17:00");
				setDays({ ...DEFAULT_DAYS });
				setListIds([]);
				setDeviceIds([]);
				setStep1Submitted(false);
				setDaysError("");
				setListsError("");
				setDevicesError("");
				setError("");
			}
		},
	);

	const toggleList = (id: number) => {
		setListIds((prev) => {
			const next = prev.includes(id)
				? prev.filter((l) => l !== id)
				: [...prev, id];
			if (next.length > 0) setListsError("");
			return next;
		});
	};

	const toggleDevice = (id: number) => {
		setDeviceIds((prev) => {
			const next = prev.includes(id)
				? prev.filter((d) => d !== id)
				: [...prev, id];
			if (next.length > 0) setDevicesError("");
			return next;
		});
	};

	const handleClose = () => {
		setStep1Submitted(false);
		setDaysError("");
		setListsError("");
		setDevicesError("");
		setName("");
		setStartTime("08:00");
		setEndTime("17:00");
		setDays({ ...DEFAULT_DAYS });
		setListIds([]);
		setDeviceIds([]);
		setError("");
		props.onClose();
	};

	const handleBeforeNext = (step: number) => {
		if (step === 0 && !props.schedule?.isDefault) {
			setStep1Submitted(true);
			const noDays = !Object.values(days()).some(Boolean);
			if (noDays) setDaysError("Select at least one day");
			else setDaysError("");
			return (
				!!name().trim() &&
				!noDays &&
				!scheduleTime(startTime()) &&
				!scheduleTime(endTime())
			);
		}
		return true;
	};

	const handleSubmit = async () => {
		try {
			setError("");
			const schedule = props.schedule;
			if (schedule) {
				await updateSchedule(
					schedule.id,
					name(),
					startTime(),
					endTime(),
					schedule.active,
					days(),
					listIds(),
					deviceIds(),
				);
			} else {
				await createSchedule(
					name(),
					startTime(),
					endTime(),
					days(),
					listIds(),
					deviceIds(),
				);
			}
			setName("");
			setStartTime("08:00");
			setEndTime("17:00");
			setDays({ ...DEFAULT_DAYS });
			setListIds([]);
			setDeviceIds([]);
			setStep1Submitted(false);
			setDaysError("");
			setListsError("");
			props.onSaved();
		} catch {
			setError(`Failed to ${isEditMode() ? "update" : "create"} schedule.`);
		}
	};

	return (
		<MultiStepModal
			title={title()}
			open={props.open}
			onClose={handleClose}
			onConfirm={handleSubmit}
			onBeforeNext={handleBeforeNext}
			emptyMessage="Add a blocklist or device before editing the default schedule."
			error={error()}
		>
			{!props.schedule?.isDefault && (
				<MultiStepModal.Step>
					<div class="flex flex-col gap-8">
						<TextInput
							label="SCHEDULE NAME"
							placeholder="School Hours"
							value={name()}
							onInput={(e) => setName(e.currentTarget.value)}
							validate={required()}
							showError={step1Submitted()}
						/>
						<DaysInput
							label="ACTIVE DAYS"
							value={days()}
							onChange={(d) => {
								setDays(d);
								if (Object.values(d).some(Boolean)) setDaysError("");
							}}
							error={daysError()}
						/>
						<div class="grid grid-cols-1 sm:grid-cols-2 gap-4 sm:gap-8">
							<TimeInput
								label="TIME START"
								validate={scheduleTime}
								showError={step1Submitted()}
								value={startTime()}
								onInput={(e) => setStartTime(e.currentTarget.value)}
							/>
							<TimeInput
								label="TIME END"
								validate={scheduleTime}
								showError={step1Submitted()}
								value={endTime()}
								onInput={(e) => setEndTime(e.currentTarget.value)}
							/>
						</div>
					</div>
				</MultiStepModal.Step>
			)}
			{(lists()?.length ?? 0) > 0 && (
				<MultiStepModal.Step>
					<div class="flex flex-col gap-1">
						<p class="font-medium text-zinc-500 text-sm tracking-wider">
							SELECT BLOCKLISTS
						</p>
						<div class="flex flex-col divide-y divide-zinc-100">
							<For each={lists()}>
								{(list) => (
									<CheckboxInput
										label={list.name}
										description={list.description}
										checked={listIds().includes(list.id)}
										onChange={() => toggleList(list.id)}
									/>
								)}
							</For>
						</div>
						{listsError() && (
							<p class="text-xs text-red-700 mt-2">{listsError()}</p>
						)}
					</div>
				</MultiStepModal.Step>
			)}
			{(devices()?.length ?? 0) > 0 && (
				<MultiStepModal.Step>
					<div class="flex flex-col gap-1">
						<p class="font-medium text-zinc-500 text-sm tracking-wider">
							APPLY TO DEVICES
						</p>
						<div class="flex flex-col divide-y divide-zinc-100">
							<For each={devices()}>
								{(device) => (
									<CheckboxInput
										label={device.name}
										icon={osIcon(device.os)}
										checked={deviceIds().includes(device.id)}
										onChange={() => toggleDevice(device.id)}
									/>
								)}
							</For>
						</div>
						{devicesError() && (
							<p class="text-xs text-red-700 mt-2">{devicesError()}</p>
						)}
					</div>
				</MultiStepModal.Step>
			)}
		</MultiStepModal>
	);
}
