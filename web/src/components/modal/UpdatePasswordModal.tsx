import { createSignal, Show } from "solid-js";
import { useAuth } from "~/context/AuthContext";
import { changePassword } from "~/lib/api";
import { validateNewPassword, validatePassword } from "~/lib/authFields";
import { compose } from "~/lib/validate";
import TextInput from "../form/TextInput";
import Modal from "./Modal";

interface Props {
	open: boolean;
	onClose: () => void;
}

export default function UpdatePasswordModal(props: Props) {
	const auth = useAuth();
	const [currentPassword, setCurrentPassword] = createSignal("");
	const [newPassword, setNewPassword] = createSignal("");
	const [confirmPassword, setConfirmPassword] = createSignal("");
	const [submitted, setSubmitted] = createSignal(false);
	const [error, setError] = createSignal<string | undefined>(undefined);
	const [loading, setLoading] = createSignal(false);

	const validateConfirmation = compose(validatePassword, (value) =>
		value === newPassword() ? undefined : "Passwords do not match",
	);

	const resetForm = () => {
		setCurrentPassword("");
		setNewPassword("");
		setConfirmPassword("");
		setSubmitted(false);
		setError(undefined);
	};

	const handleConfirm = async () => {
		if (loading()) return;
		setSubmitted(true);
		setError(undefined);

		if (
			validatePassword(currentPassword()) ||
			validateNewPassword(newPassword()) ||
			validateConfirmation(confirmPassword())
		)
			return;

		setLoading(true);
		try {
			await changePassword(currentPassword(), newPassword());
			await auth.logout();
			resetForm();
			props.onClose();
		} catch (err) {
			const msg = err instanceof Error ? err.message : String(err);
			setError(
				msg.includes("incorrect")
					? "Current password is incorrect."
					: "Failed to change password. Please try again.",
			);
		} finally {
			setLoading(false);
		}
	};

	return (
		<Modal
			title="Change Password"
			open={props.open}
			onClose={() => {
				resetForm();
				props.onClose();
			}}
			onConfirm={handleConfirm}
			confirmLabel={loading() ? "UPDATING..." : "UPDATE PASSWORD"}
		>
			<div class="flex flex-col gap-4">
				<TextInput
					label="CURRENT PASSWORD"
					type="password"
					placeholder="••••••••"
					value={currentPassword()}
					onInput={(e) => setCurrentPassword(e.currentTarget.value)}
					validate={validatePassword}
					showError={submitted()}
				/>
				<TextInput
					label="NEW PASSWORD"
					type="password"
					placeholder="••••••••"
					value={newPassword()}
					onInput={(e) => setNewPassword(e.currentTarget.value)}
					validate={validateNewPassword}
					showError={submitted()}
				/>
				<TextInput
					label="CONFIRM NEW PASSWORD"
					type="password"
					placeholder="••••••••"
					value={confirmPassword()}
					onInput={(e) => setConfirmPassword(e.currentTarget.value)}
					validate={validateConfirmation}
					showError={submitted()}
				/>
				<Show when={error()}>
					<p class="text-sm text-red-700">{error()}</p>
				</Show>
			</div>
		</Modal>
	);
}
