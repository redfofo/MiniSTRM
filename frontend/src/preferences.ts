import { create } from 'zustand';

export type ThemeMode = 'system' | 'light' | 'dark';

function readSetting(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

function writeSetting(key: string, value: string): boolean {
  try {
    localStorage.setItem(key, value);
    return true;
  } catch {
    return false;
  }
}

const systemDarkQuery = typeof matchMedia === 'function' ? matchMedia('(prefers-color-scheme: dark)') : undefined;

interface PreferencesState {
  theme: ThemeMode;
  systemDark: boolean;
  setTheme: (value: ThemeMode) => void;
}

function initialTheme(): ThemeMode {
  const stored = readSetting('ministrm-theme');
  return stored === 'light' || stored === 'dark' ? stored : 'system';
}

export const usePreferences = create<PreferencesState>()((set) => ({
  theme: initialTheme(),
  systemDark: !!systemDarkQuery?.matches,
  setTheme(value) {
    set({ theme: value });
    writeSetting('ministrm-theme', value);
  },
}));

export function isDark(theme: ThemeMode, systemDark = !!systemDarkQuery?.matches): boolean {
  return theme === 'dark' || (theme === 'system' && systemDark);
}

/** Keeps the `dark` class and browser chrome color in sync with the preference and OS setting. */
export function syncTheme() {
  if (typeof document === 'undefined') return () => {};
  const apply = () => {
    const state = usePreferences.getState();
    const dark = isDark(state.theme, state.systemDark);
    document.documentElement.classList.toggle('dark', dark);
    document.querySelector('meta[name="theme-color"]')?.setAttribute('content', dark ? '#0a0a0a' : '#ffffff');
  };
  const onSystemChange = () => {
    usePreferences.setState({ systemDark: !!systemDarkQuery?.matches });
  };
  apply();
  const unsubscribe = usePreferences.subscribe((state, previous) => {
    if (state.theme !== previous.theme || state.systemDark !== previous.systemDark) apply();
  });
  systemDarkQuery?.addEventListener('change', onSystemChange);
  return () => {
    unsubscribe();
    systemDarkQuery?.removeEventListener('change', onSystemChange);
  };
}
