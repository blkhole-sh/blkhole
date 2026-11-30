import { createResource, createSignal, For, Show } from "solid-js";
import PageShell from "~/components/layout/PageShell";
import ListModal from "~/components/modal/ListModal";
import ListTile from "~/components/tile/ListTile";
import EmptyState from "~/components/ui/EmptyState";
import { getLists } from "~/lib/api";
import { useScrollToHash } from "~/lib/hooks";
import type { List } from "~/lib/model";

export default function Lists() {
	const [modalOpen, setModalOpen] = createSignal(false);
	const [editingList, setEditingList] = createSignal<List | null>(null);
	const [lists, { refetch }] = createResource(getLists);
	useScrollToHash(() => lists.state === "ready");

	const handleCreate = () => {
		setEditingList(null);
		setModalOpen(true);
	};

	const handleEdit = (list: List) => {
		setEditingList(list);
		setModalOpen(true);
	};

	const handleSaved = () => {
		setModalOpen(false);
		setEditingList(null);
		refetch();
	};

	return (
		<div class="min-w-0 flex flex-col md:h-dvh md:overflow-hidden">
			<PageShell
				title="Blocklists"
				description="Domains that get pulled into the void."
				cta="CREATE BLOCKLIST"
				onCTA={handleCreate}
				contentClass="p-4 sm:p-6 lg:p-12 md:overflow-y-auto"
			>
				<Show
					when={(lists()?.length ?? 0) > 0}
					fallback={
						<Show when={!lists.loading}>
							<EmptyState
								message="blkhole is letting everything escape"
								subtitle="Create a blocklist to start pulling domains into the void"
							/>
						</Show>
					}
				>
					<div class="divide-y divide-zinc-200">
						<For each={lists()}>
							{(list, index) => (
								<ListTile
									list={list}
									first={index() === 0}
									onEdit={handleEdit}
									onDeleted={refetch}
								/>
							)}
						</For>
					</div>
				</Show>
				<ListModal
					open={modalOpen()}
					list={editingList()}
					onClose={() => setModalOpen(false)}
					onSaved={handleSaved}
				/>
			</PageShell>
		</div>
	);
}
