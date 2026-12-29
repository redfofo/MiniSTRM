import { create } from 'zustand';
import { api, type AuthStatus } from './api';
import { queryClient } from './query';

interface AuthState {
  ready: boolean;
  loading: boolean;
  authenticated: boolean;
  username: string;
  mustChange: boolean;
  initialPasswordHint: boolean;
  error: string;
  load: () => Promise<AuthStatus>;
  login: (username: string, password: string) => Promise<AuthStatus>;
  logout: () => Promise<void>;
  markLoggedOut: () => void;
}

export const useAuth = create<AuthState>()((set) => ({
  ready: false,
  loading: false,
  authenticated: false,
  username: '',
  mustChange: false,
  initialPasswordHint: false,
  error: '',
  async load() {
    set({ loading: true, error: '' });
    try {
      const st = await api.authStatus();
      set({
        ready: true,
        loading: false,
        authenticated: st.authenticated,
        username: st.username || '',
        mustChange: st.must_change,
        initialPasswordHint: Boolean(st.initial_password_hint),
      });
      return st;
    } catch (err) {
      set({
        ready: true,
        loading: false,
        error: err instanceof Error ? err.message : '无法读取登录状态',
      });
      throw err;
    }
  },
  async login(username, password) {
    const st = await api.login(username, password);
    set({
      ready: true,
      authenticated: st.authenticated,
      username: st.username || 'admin',
      mustChange: st.must_change,
      initialPasswordHint: false,
      error: '',
    });
    return st;
  },
  async logout() {
    await api.logout();
    queryClient.clear();
    set({ authenticated: false, username: '', mustChange: false, initialPasswordHint: false, error: '' });
  },
  markLoggedOut() {
    queryClient.clear();
    set({ authenticated: false, username: '', mustChange: false, initialPasswordHint: false });
  },
}));
