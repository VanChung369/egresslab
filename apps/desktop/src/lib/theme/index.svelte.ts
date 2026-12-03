export const themes = ['dark', 'light'] as const;

export type Theme = (typeof themes)[number];

const storageKey = 'egresslab.theme';

function isTheme(value: unknown): value is Theme {
  return themes.some((theme) => theme === value);
}

function initialTheme(): Theme {
  if (typeof window === 'undefined') return 'dark';

  try {
    const saved = window.localStorage.getItem(storageKey);
    if (isTheme(saved)) return saved;
  } catch {
    return 'dark';
  }

  return 'dark';
}

const current = $state({ theme: initialTheme() });

function apply(next: Theme): void {
  document.documentElement.dataset.theme = next;
}

if (typeof document !== 'undefined') apply(current.theme);

export function theme(): Theme {
  return current.theme;
}

export function setTheme(next: Theme): void {
  current.theme = next;
  apply(next);

  try {
    window.localStorage.setItem(storageKey, next);
  } catch {
    return;
  }
}

export function toggleTheme(): void {
  setTheme(current.theme === 'dark' ? 'light' : 'dark');
}
