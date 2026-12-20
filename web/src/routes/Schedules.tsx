import { createSignal, For, Show } from "solid-js";
import PageShell from "~/components/layout/PageShell";
import ScheduleModal from "~/components/modal/ScheduleModal";
import ScheduleTile from "~/components/tile/ScheduleTile";
import EmptyState from "~/components/ui/EmptyState";
import { getSchedules } from "~/lib/api";
import { createQuery, useScrollToHash } from "~/lib/hooks";
import type { Schedule } from "~/lib/model";

export default function Schedules() {
	const [modalOpen, setModalOpen] = createSignal(false);
	const [editingSchedule, setEditingSchedule] = createSignal<Schedule | null>(
		null,
	);
	const schedules = createQuery(() => getSchedules());
	useScrollToHash(() => schedules.ready);

	const handleCreate = () => {
		setEditingSchedule(null);
		setModalOpen(true);
	};

	const handleEdit = (schedule: Schedule) => {
		setEditingSchedule(schedule);
		setModalOpen(true);
	};

	const handleSaved = () => {
		setModalOpen(false);
		setEditingSchedule(null);
		schedules.refetch();
	};

	return (
		<div class="min-w-0 flex flex-col md:h-dvh md:overflow-hidden">
			<PageShell
				title="Schedules"
				description="When the void opens and closes."
				cta="CREATE SCHEDULE"
				onCTA={handleCreate}
				contentClass="p-4 sm:p-6 lg:p-12 md:overflow-y-auto"
			>
				<Show
					when={(schedules()?.length ?? 0) > 0}
					fallback={
						<Show when={!schedules.loading}>
							<EmptyState
								message="blkhole exists outside of time"
								subtitle="Create a schedule to control when blocking occurs"
							/>
						</Show>
					}
				>
					<div class="divide-y divide-zinc-200">
						<For each={schedules()}>
							{(schedule, index) => (
								<ScheduleTile
									schedule={schedule}
									first={index() === 0}
									onEdit={handleEdit}
									onDeleted={() => schedules.refetch()}
									onUpdated={() => schedules.refetch()}
								/>
							)}
						</For>
					</div>
				</Show>
				<ScheduleModal
					open={modalOpen()}
					schedule={editingSchedule()}
					onClose={() => setModalOpen(false)}
					onSaved={handleSaved}
				/>
			</PageShell>
		</div>
	);
}
