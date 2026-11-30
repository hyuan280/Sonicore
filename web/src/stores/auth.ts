import { create } from "zustand";
import type { User, Role } from "../types";
import { api } from "../api/client";
import { beginLoginSession, clearLoginSession, getLoginSession } from "../api/loginSession";
import { clearAvatarCache } from "../lib/avatarCache";

function clearAuthStorage() {
  clearLoginSession();
  localStorage.removeItem("playerState");
  localStorage.removeItem("playerQueue");
}

interface AuthState {
  user: User | null;
  token: string | null;
  loginSession: string | null;
  loading: boolean;
  allowRegistration: boolean;
  login: (username: string, password: string) => Promise<void>;
  register: (username: string, email: string, password: string) => Promise<void>;
  logout: () => Promise<void>;
  loadUser: () => Promise<void>;
  loadRegistrationStatus: () => Promise<void>;
  setUser: (patch: Partial<User>) => void;
}

let authOperation = 0;

export const useAuth = create<AuthState>((set) => ({
  user: null,
  token: localStorage.getItem("token"),
  loginSession: getLoginSession(),
  loading: false,
  allowRegistration: true,

  login: async (username, password) => {
    const operation = ++authOperation;
    const data = await api.auth.login({ username, password });
    if (operation !== authOperation) return;
    clearAuthStorage();
    const loginSession = beginLoginSession();
    localStorage.setItem("token", data.token);
    localStorage.setItem("refresh_token", data.refresh_token);
    if (data.session_token) localStorage.setItem("session_token", data.session_token);
    if (data.role) localStorage.setItem("role", data.role);
    clearAvatarCache();
    set({
      loginSession,
      token: data.token,
      user: {
        id: data.user_id,
        username: data.username,
        email: "",
        role: data.role,
        created_at: "",
      },
    });
  },

  register: async (username, email, password) => {
    const operation = ++authOperation;
    const data = await api.auth.register({ username, email, password });
    if (operation !== authOperation) return;
    clearAuthStorage();
    const loginSession = beginLoginSession();
    localStorage.setItem("token", data.token);
    localStorage.setItem("refresh_token", data.refresh_token);
    if (data.session_token) localStorage.setItem("session_token", data.session_token);
    if (data.role) localStorage.setItem("role", data.role);
    clearAvatarCache();
    set({
      loginSession,
      token: data.token,
      user: { id: data.user_id, username: data.username, email, role: data.role, created_at: "" },
    });
  },

  logout: async () => {
    authOperation++;
    const logout = api.auth.logout().catch(() => {});
    clearAuthStorage();
    clearAvatarCache();
    set({ user: null, token: null, loginSession: null });
    await logout;
  },

  loadUser: async () => {
    const session = getLoginSession();
    try {
      const u = await api.auth.me();
      if (getLoginSession() !== session) return;
      localStorage.setItem("role", u.role);
      set({ user: u });
    } catch (err) {
      if (getLoginSession() !== session) return;
      const status = (err as { status?: number } | null)?.status;
      if (status === 429 || (status !== undefined && status >= 500)) return;
      clearAuthStorage();
      set({ user: null, token: null, loginSession: null });
    }
  },

  loadRegistrationStatus: async () => {
    try {
      const data = await api.auth.registrationStatus();
      set({ allowRegistration: data.allow_registration });
    } catch {}
  },

  setUser: (patch) => set((s) => ({ user: s.user ? { ...s.user, ...patch } : s.user })),
}));

export function getRole(): Role | null {
  return (localStorage.getItem("role") as Role) || null;
}

window.addEventListener("sonicore:auth-refreshed", () => {
  useAuth.setState((state) => ({
    token: localStorage.getItem("token"),
    user: state.user ? { ...state.user, role: getRole() ?? state.user.role } : null,
  }));
});

export function isAdmin(): boolean {
  const role = getRole();
  return role === "admin" || role === "super_admin";
}
