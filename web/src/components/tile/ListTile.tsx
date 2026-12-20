import { createSignal, Show } from "solid-js";
import ActionButton from "~/components/ui/ActionButton";
import { deleteList } from "~/lib/api";
import type { List } from "~/lib/model";
import DeleteModal from "../modal/DeleteModal";

interface Props {
	list: List;
	first?: boolean;
	onEdit: (list: List) => void;
	onDeleted: () => void;
}

export default function ListTile(props: Props) {
	const [deleteOpen, setDeleteOpen] = createSignal(false);

	return (
		<div
			id={`list-${props.list.id}`}
			class={[
				"py-5 flex flex-col gap-3 sm:flex-row sm:items-center sm:gap-4 xl:gap-8",
				{ "pt-0": props.first },
			]}
		>
			<div class="min-w-0 flex flex-col gap-1 wrap-anywhere sm:flex-1">
				<p class="min-h-6.5 font-medium tracking-wider xl:truncate">
					{props.list.name}
				</p>
				<Show when={props.list.isDefault}>
					<p class="max-w-xl text-sm leading-normal text-zinc-500">
						{props.list.description}
					</p>
				</Show>
			</div>
			<p
				class={[
					"flex-shrink-0 text-sm text-zinc-500",
					{
						"xl:w-36": !props.list.isDefault,
						"sm:ml-auto": props.list.isDefault,
					},
				]}
			>
				{props.list.rules.toLocaleString()} rules
			</p>
			<Show when={!props.list.isDefault}>
				<div class="flex shrink-0 flex-wrap gap-6 sm:justify-end xl:w-36">
					<ActionButton onclick={() => props.onEdit(props.list)}>
						EDIT
					</ActionButton>
					<ActionButton onclick={() => setDeleteOpen(true)}>
						DELETE
					</ActionButton>
				</div>
			</Show>
			<DeleteModal
				open={deleteOpen()}
				name={props.list.name}
				onClose={() => setDeleteOpen(false)}
				onConfirm={async () => {
					await deleteList(props.list.id);
					setDeleteOpen(false);
					props.onDeleted();
				}}
			/>
		</div>
	);
}
