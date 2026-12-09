import { afterEach, describe, expect, it, vi } from 'vitest';

const nodeFs = 'node:fs';
const { readFileSync } = (await import(/* @vite-ignore */ nodeFs)) as {
  readFileSync(path: URL, encoding: 'utf8'): string;
};

const read = (path: string) => readFileSync(new URL(path, import.meta.url), 'utf8');
const tokens = read('../styles/tokens.css');
const fonts = read('../styles/fonts.css');

const loadedFamilies = new Set(
  [...fonts.matchAll(/@import '([^']+)'/g)].flatMap(([, module]) =>
    [...read(`../../../node_modules/${module}`).matchAll(/font-family:\s*'([^']+)'/g)].map(
      ([, family]) => family
    )
  )
);

type Storage = { getItem(key: string): string | null; setItem(key: string, value: string): void };

function memoryStorage(saved: Map<string, string>): Storage {
  return {
    getItem: (key) => saved.get(key) ?? null,
    setItem: (key, value) => void saved.set(key, value)
  };
}

const unreadableStorage: Storage = {
  getItem: () => {
    throw new Error('storage disabled');
  },
  setItem: () => {
    throw new Error('storage disabled');
  }
};

function start(localStorage: Storage) {
  const root = { dataset: {} as Record<string, string>, lang: '' };
  vi.stubGlobal('window', { localStorage, navigator: { language: 'en-US' } });
  vi.stubGlobal('document', { documentElement: root });
  vi.resetModules();
  return root;
}

function declarations(selector: string): string {
  const escaped = selector.replace(/[()[\]]/g, '\\$&');
  return new RegExp(`(?:^|\\n)${escaped}\\s*\\{([^}]*)\\}`).exec(tokens)?.[1] ?? '';
}

function fontSans(selector: string): string[] {
  const value = /--font-sans:\s*([^;]+);/.exec(declarations(selector))?.[1] ?? '';
  return value.split(',').map((family) => family.trim().replace(/^'|'$/g, ''));
}

describe('theme preference', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('is saved and restored on the next start', async () => {
    const saved = new Map<string, string>();

    start(memoryStorage(saved));
    const first = await import('./index.svelte');
    const chosen = first.themes.find((theme) => theme !== first.theme())!;
    first.setTheme(chosen);

    const root = start(memoryStorage(saved));
    const next = await import('./index.svelte');

    expect(next.theme()).toBe(chosen);
    expect(root.dataset.theme).toBe(chosen);
  });

  it('starts with the default when the saved value is unknown or unreadable', async () => {
    const saved = new Map<string, string>();

    start(memoryStorage(saved));
    const first = await import('./index.svelte');
    const fallback = first.theme();
    first.toggleTheme();
    for (const key of saved.keys()) saved.set(key, 'sepia');

    start(memoryStorage(saved));
    expect((await import('./index.svelte')).theme()).toBe(fallback);

    const root = start(unreadableStorage);
    expect((await import('./index.svelte')).theme()).toBe(fallback);
    expect(root.dataset.theme).toBe(fallback);
  });
});

describe('Vietnamese font', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('is a loaded font that leads the sans stack under :lang(vi) only', () => {
    const [vietnamese] = fontSans(':root:lang(vi)');
    const sans = fontSans(':root');

    expect(loadedFamilies).toContain(vietnamese);
    expect(loadedFamilies).toContain(sans[0]);
    expect(sans).not.toContain(vietnamese);
  });

  it('follows the chosen language, also after a restart', async () => {
    const saved = new Map<string, string>();

    const root = start(memoryStorage(saved));
    const i18n = await import('$lib/i18n/index.svelte');
    expect(root.lang).toBe('en');
    i18n.setLocale('vi');
    expect(root.lang).toBe('vi');

    const restarted = start(memoryStorage(saved));
    await import('$lib/i18n/index.svelte');
    expect(restarted.lang).toBe('vi');
  });
});
