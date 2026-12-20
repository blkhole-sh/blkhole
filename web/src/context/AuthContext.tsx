import { createContext, type ParentProps, useContext } from "solid-js";
import { type AuthStore, createAuthStore } from "./authStore";

export { type AuthStore, createAuthStore };

const AuthContext = createContext<AuthStore>();

export const useAuth = (): AuthStore => useContext(AuthContext);

export default function AuthProvider(props: ParentProps) {
	const store = createAuthStore();
	return <AuthContext value={store}>{props.children}</AuthContext>;
}
