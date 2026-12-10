import { create } from 'zustand';
import { toast } from '../components/Toast';

export type ThemeMode = 'system' | 'light' | 'dark';
export type ResolvedTheme = 'light' | 'dark';

interface ThemeState {
  themeMode: ThemeMode;
  resolvedTheme: ResolvedTheme;
  themePending: boolean;
  setThemeMode: (mode: ThemeMode) => Promise<void>;
}

declare global {
  interface Window {
    sbmDesktopTheme?: {
      getMode: () => Promise<ThemeMode>;
      setMode: (mode: ThemeMode) => Promise<void>;
    };
  }
}

const STORAGE_KEY = 'sbm-theme-mode';

const getSystemTheme = (): ResolvedTheme => {
  if (typeof window === 'undefined') return 'dark';
  return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches
    ? 'dark'
    : 'light';
};

const resolveTheme = (mode: ThemeMode): ResolvedTheme => {
  if (mode === 'system') {
    return getSystemTheme();
  }
  return mode;
};

const applyThemeToDOM = (resolved: ResolvedTheme) => {
  if (typeof document === 'undefined') return;
  const root = document.documentElement;
  if (resolved === 'dark') {
    root.classList.add('dark');
    root.classList.remove('light');
    root.setAttribute('data-theme', 'dark');
    root.style.colorScheme = 'dark';
  } else {
    root.classList.add('light');
    root.classList.remove('dark');
    root.setAttribute('data-theme', 'light');
    root.style.colorScheme = 'light';
  }
};

export const useTheme = create<ThemeState>((set, get) => {
  const desktopTheme = typeof window === 'undefined' ? undefined : window.sbmDesktopTheme;
  const initialMode =
    typeof window !== 'undefined' && !desktopTheme
      ? (localStorage.getItem(STORAGE_KEY) as ThemeMode) || 'system'
      : 'system';
  const initialResolved = resolveTheme(initialMode);
  const applyMode = (mode: ThemeMode) => {
    const resolvedTheme = resolveTheme(mode);
    applyThemeToDOM(resolvedTheme);
    set({ themeMode: mode, resolvedTheme });
  };

  if (typeof window !== 'undefined') {
    applyThemeToDOM(initialResolved);
    if (desktopTheme) {
      void desktopTheme.getMode()
        .then(applyMode)
        .catch(() => toast.error('读取桌面主题失败'))
        .finally(() => set({ themePending: false }));
    }

    // 监听系统主题变化
    if (window.matchMedia) {
      const media = window.matchMedia('(prefers-color-scheme: dark)');
      const listener = () => {
        if (get().themeMode === 'system') {
          applyMode('system');
        }
      };
      if (media.addEventListener) {
        media.addEventListener('change', listener);
      } else if (typeof media.addListener === 'function') {
        // Safari 14 以前只支持已废弃的 addListener。
        media.addListener(listener);
      }
    }
  }

  return {
    themeMode: initialMode,
    resolvedTheme: initialResolved,
    themePending: Boolean(desktopTheme),
    setThemeMode: async (mode: ThemeMode) => {
      if (desktopTheme) {
        if (get().themePending) return;
        set({ themePending: true });
        try {
          await desktopTheme.setMode(mode);
          applyMode(mode);
        } catch {
          toast.error('保存桌面主题失败');
        } finally {
          set({ themePending: false });
        }
      } else {
        if (typeof window !== 'undefined') {
          localStorage.setItem(STORAGE_KEY, mode);
        }
        applyMode(mode);
      }
    },
  };
});
