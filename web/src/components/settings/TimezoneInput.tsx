import { createUniqueId, For } from "solid-js";
import { browserTimezone } from "~/lib/timezone";
import TextInput from "../form/TextInput";

interface Props {
	value: string;
	onInput: (value: string) => void;
	error?: string | undefined;
}

export default function TimezoneInput(props: Props) {
	const id = createUniqueId();
	const zones = [
		...new Set([
			"UTC",
			props.value,
			browserTimezone(),
			...(globalThis.Intl?.supportedValuesOf?.("timeZone") ?? []),
		]),
	];
	return (
		<>
			<TextInput
				label="TIMEZONE"
				list={id}
				value={props.value}
				onInput={(event) => props.onInput(event.currentTarget.value)}
				hint="Schedules and hourly activity use this IANA timezone, e.g. Europe/Berlin."
				error={props.error}
			/>
			<datalist id={id}>
				<For each={zones}>{(zone) => <option value={zone} />}</For>
			</datalist>
		</>
	);
}
