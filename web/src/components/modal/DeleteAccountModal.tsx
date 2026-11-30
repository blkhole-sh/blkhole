import { createSignal, Show } from "solid-js";
import { useAuth } from "~/context/AuthContext";
import { deleteAccount } from "~/lib/api";
import Modal from "./Modal";

interface Props {
	open: boolean;
	onClose: () => void;
}

export async function deleteAccountAndLogout(
	auth: Pick<ReturnType<typeof useAuth>, "logout">,
) {
	await deleteAccount();
	await auth.logout();
}

export default function DeleteAccountModal(props: Props) {
	const auth = useAuth();
	const [error, setError] = createSignal("");
	const [deleting, setDeleting] = createSignal(false);

	const handleDeleteAccount = async () => {
		if (deleting()) return;
		setDeleting(true);
		setError("");
		try {
			await deleteAccountAndLogout(auth);
		} catch {
			setError("Unable to delete your account. Please try again.");
		} finally {
			setDeleting(false);
		}
	};

	return (
		<Modal
			title="Delete Account"
			open={props.open}
			onClose={() => {
				setError("");
				props.onClose();
			}}
			onConfirm={handleDeleteAccount}
			confirmLabel={deleting() ? "DELETING..." : "DELETE"}
		>
			<p class="text-sm text-zinc-500">
				Are you sure you want to delete your account? All your devices, lists,
				and schedules will be permanently removed. This action cannot be undone.
			</p>
			<Show when={error()}>
				<p class="text-sm text-red-700" role="alert">
					{error()}
				</p>
			</Show>
		</Modal>
	);
}
