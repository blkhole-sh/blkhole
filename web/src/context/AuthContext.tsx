import {
	createContext,
	createSignal,
	type ParentProps,
	useContext,
} from "solid-js";
import {
	login as apiLogin,
	logout as apiLogout,
	register as apiRegister,
	isSignedOut,
	RefreshRejected,
	refreshAuth,
	SessionChanged,
} from "~/lib/api";
import type { User } from "~/lib/model";
import { browserTimezone } from "~/lib/timezone";

type AuthStore = {
	user: () => User | null;
	login: (
		email: string,
		password: string,
		code?: string,
	) => Promise<"authenticated" | "requiresTwoFactor">;
	register: (email: string, password: string) => Promise<void>;
	logout: () => Promise<void>;
	isAuthenticated: () => boolean;
	checkAuth: () => Promise<void>;
	updateUser: (user: User) => void;
};

const AuthContext = createContext<AuthStore>();

export const useAuth = (): AuthStore => {
	const context = useContext(AuthContext);
	if (!context) throw new Error("useAuth must be used within AuthProvider");
	return context;
};

const loadUser = (): User | null => {
	if (isSignedOut()) return null;
	const saved = localStorage.getItem("user");
	if (!saved) return null;
	try {
		return JSON.parse(saved);
	} catch {
		localStorage.removeItem("user");
		return null;
	}
};

export function createAuthStore(): AuthStore {
	const [user, setUser] = createSignal<User | null>(loadUser());

	const login: AuthStore["login"] = async (email, password, code) => {
		const result = await apiLogin(email, password, code);
		setUser(loadUser());
		return result.requiresTwoFactor ? "requiresTwoFactor" : "authenticated";
	};

	const register = async (email: string, password: string) => {
		await apiRegister(email, password, browserTimezone());
		setUser(loadUser());
	};

	const logout = () => {
		const done = apiLogout();
		setUser(null);
		return done;
	};

	const checkAuth = async () => {
		try {
			await refreshAuth();
		} catch (err) {
			if (err instanceof SessionChanged) return;
			if (!(err instanceof RefreshRejected)) throw err;
		}
		setUser(loadUser());
	};

	const isAuthenticated = () => Boolean(user());
	const updateUser = (updated: User) => {
		localStorage.setItem("user", JSON.stringify(updated));
		setUser(updated);
	};

	return {
		user,
		login,
		register,
		logout,
		isAuthenticated,
		checkAuth,
		updateUser,
	};
}

export default function AuthProvider(props: ParentProps) {
	const store = createAuthStore();
	return (
		<AuthContext.Provider value={store}>{props.children}</AuthContext.Provider>
	);
}
