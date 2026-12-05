import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

type Listen = () => Promise<() => void>;

const tauri = vi.hoisted(() => ({
  inTauri: true,
  minimized: false as boolean | Error,
  reads: 0,
  pending: [] as (() => void)[],
  hold: false,
  hang: false,
  resized: undefined as (() => void) | undefined,
  focused: undefined as (() => void) | undefined,
  onResized: undefined as Listen | undefined,
  onFocusChanged: undefined as Listen | undefined,
  windowFails: false
}));

vi.mock('@tauri-apps/api/core', () => ({ isTauri: () => tauri.inTauri }));
vi.mock('@tauri-apps/api/window', () => ({
  getCurrentWindow: () => {
    if (tauri.windowFails) throw new Error('no window');
    return {
      isMinimized: () => {
        tauri.reads += 1;
        if (tauri.hang) return new Promise<boolean>(() => {});
        const value = tauri.minimized;
        const answer = () =>
          value instanceof Error ? Promise.reject(value) : Promise.resolve(value);
        if (!tauri.hold) return answer();
        return new Promise<boolean>((resolve, reject) =>
          tauri.pending.push(() => answer().then(resolve, reject))
        );
      },
      onResized: (handler: () => void) => {
        tauri.resized = handler;
        return tauri.onResized ? tauri.onResized() : Promise.resolve(() => {});
      },
      onFocusChanged: (handler: () => void) => {
        tauri.focused = handler;
        return tauri.onFocusChanged ? tauri.onFocusChanged() : Promise.resolve(() => {});
      }
    };
  }
}));

class FakeDocument extends EventTarget {
  hidden = false;
  show(hidden: boolean) {
    this.hidden = hidden;
    this.dispatchEvent(new Event('visibilitychange'));
  }
}

const settle = () => vi.advanceTimersByTimeAsync(0);
const refused: Listen = () => Promise.reject(new Error('denied'));

describe('visibility', () => {
  let page: FakeDocument;

  beforeEach(() => {
    vi.resetModules();
    vi.useFakeTimers();
    vi.setSystemTime(0);
    Object.assign(tauri, {
      inTauri: true,
      minimized: false,
      reads: 0,
      pending: [],
      hold: false,
      hang: false,
      resized: undefined,
      focused: undefined,
      onResized: undefined,
      onFocusChanged: undefined,
      windowFails: false
    });
    page = new FakeDocument();
    vi.stubGlobal('window', globalThis);
    vi.stubGlobal('document', page);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  async function watch() {
    const visibility = await import('./visibility');
    const changes: boolean[] = [];
    const stop = visibility.onVisibilityChange(() => changes.push(visibility.pageHidden()));
    await settle();
    return { ...visibility, changes, stop };
  }

  async function resize(minimized: boolean | Error) {
    tauri.minimized = minimized;
    tauri.resized?.();
    await settle();
  }

  it('outside Tauri follows the document only', async () => {
    tauri.inTauri = false;
    const { pageHidden, changes } = await watch();
    page.show(true);
    page.show(false);
    expect(changes).toEqual([true, false]);
    expect(pageHidden()).toBe(false);
    expect(tauri.reads).toBe(0);
  });

  it('a minimised window is hidden, a restored one shown; a resize that changes nothing is silent', async () => {
    const { pageHidden, changes } = await watch();
    expect(tauri.reads).toBe(1);
    await resize(true);
    expect(pageHidden()).toBe(true);
    await resize(true);
    await resize(false);
    await resize(false);
    expect(changes).toEqual([true, false]);
    expect(pageHidden()).toBe(false);
  });

  it('a restore heard only as a focus change is read too', async () => {
    const { pageHidden } = await watch();
    await resize(true);
    tauri.minimized = false;
    tauri.focused?.();
    await settle();
    expect(pageHidden()).toBe(false);
  });

  it('a window minimised at the start is hidden from the first read', async () => {
    tauri.minimized = true;
    const { pageHidden, changes } = await watch();
    expect(pageHidden()).toBe(true);
    expect(changes).toEqual([true]);
  });

  it('pageHidden alone starts the watch', async () => {
    tauri.minimized = true;
    const { pageHidden } = await import('./visibility');
    expect(pageHidden()).toBe(false);
    await settle();
    expect(pageHidden()).toBe(true);
  });

  // [case, setup, reads expected at the start]
  const failures: [string, () => void, number][] = [
    ['a failed read', () => (tauri.minimized = new Error('denied')), 1],
    [
      'both listeners refused, the window minimised: nothing read',
      () => {
        tauri.minimized = true;
        tauri.onResized = refused;
        tauri.onFocusChanged = refused;
      },
      0
    ],
    ['no window', () => (tauri.windowFails = true), 0]
  ];

  it.each(failures)(
    '%s counts as shown, and the document still counts',
    async (_, setup, reads) => {
      setup();
      const { pageHidden, changes } = await watch();
      expect(tauri.reads).toBe(reads);
      expect(pageHidden()).toBe(false);
      page.show(true);
      expect(changes).toEqual([true]);
    }
  );

  it('a failed or unanswered read after a minimised one counts as shown', async () => {
    const { pageHidden } = await watch();
    await resize(true);
    await resize(new Error('denied'));
    expect(pageHidden()).toBe(false);

    await resize(true);
    tauri.hang = true;
    await resize(true);
    expect(pageHidden()).toBe(true);
    await vi.advanceTimersByTimeAsync(2_000);
    expect(pageHidden()).toBe(false);

    tauri.hang = false;
    await resize(true);
    expect(pageHidden()).toBe(true);
  });

  it('resizes during a read are folded into one more read, which decides', async () => {
    const { pageHidden } = await watch();
    tauri.hold = true;
    tauri.minimized = false;
    for (let i = 0; i < 5; i += 1) tauri.resized?.();
    tauri.minimized = true;
    while (tauri.pending.length) {
      tauri.pending.shift()?.();
      await settle();
    }
    expect(tauri.reads).toBe(3);
    expect(pageHidden()).toBe(true);
  });

  it('a stopped listener hears neither the document nor the window', async () => {
    const { changes, stop } = await watch();
    stop();
    page.show(true);
    await resize(true);
    expect(changes).toEqual([]);
  });

  it('polls stop while minimised and a read that fell due runs on restore', async () => {
    await watch();
    const { startPolling } = await import('./polling');
    const reads: number[] = [];
    const stop = startPolling(async () => {
      reads.push(Date.now() / 1000);
    }, 15_000);
    await vi.advanceTimersByTimeAsync(5_000);
    await resize(true);
    await vi.advanceTimersByTimeAsync(35_000);
    expect(reads).toEqual([0]);
    await resize(false);
    await vi.advanceTimersByTimeAsync(15_000);
    stop();
    expect(reads).toEqual([0, 40, 55]);
  });
});
