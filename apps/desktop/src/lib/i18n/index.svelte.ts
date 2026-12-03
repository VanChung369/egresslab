import { en, type MessageKey } from './messages/en';
import { vi } from './messages/vi';

export const locales = [
  { code: 'en', name: 'English' },
  { code: 'vi', name: 'Tiếng Việt' }
] as const;

export type Locale = (typeof locales)[number]['code'];

export type { MessageKey };

const dictionaries: Record<Locale, Record<MessageKey, string>> = { en, vi };

const storageKey = 'egresslab.locale';

function isLocale(value: unknown): value is Locale {
  return locales.some((locale) => locale.code === value);
}

function initialLocale(): Locale {
  if (typeof window === 'undefined') return 'en';

  try {
    const saved = window.localStorage.getItem(storageKey);
    if (isLocale(saved)) return saved;
  } catch {
    return browserLocale();
  }

  return browserLocale();
}

function browserLocale(): Locale {
  return window.navigator.language.toLowerCase().startsWith('vi') ? 'vi' : 'en';
}

const current = $state({ locale: initialLocale() });

if (typeof document !== 'undefined') document.documentElement.lang = current.locale;

export function locale(): Locale {
  return current.locale;
}

export function setLocale(next: Locale): void {
  current.locale = next;
  document.documentElement.lang = next;

  try {
    window.localStorage.setItem(storageKey, next);
  } catch {
    return;
  }
}

export function hasMessage(key: string): key is MessageKey {
  return Object.hasOwn(en, key);
}

export function t(key: MessageKey, params: Record<string, string | number> = {}): string {
  const text = dictionaries[current.locale][key] ?? en[key];

  return text.replace(/\{(\w+)\}/g, (match, name: string) =>
    Object.hasOwn(params, name) ? String(params[name]) : match
  );
}

export function formatDateTime(value: string): string {
  return new Date(value).toLocaleString(current.locale);
}
