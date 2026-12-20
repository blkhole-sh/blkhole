import type { AuthStore } from "~/context/authStore";
import { deleteAccount } from "~/lib/api";

export async function deleteAccountAndLogout(auth: Pick<AuthStore, "logout">) {
	await deleteAccount();
	await auth.logout();
}
