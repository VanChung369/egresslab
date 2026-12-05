import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// The window stands for a minimised one, which document.hidden does not report on Windows.
const page = vi.hoisted(() => ({ hidden: false, listeners: new Set<() => void>() }));
const checks = vi.hoisted(() => [] as number[]);

vi.mock('$lib/state/visibility', () => ({
  pageHidden: () => page.hidden,
  onVisibilityChange: (listener: () => void) => {
    page.listeners.add(listener);
    return () => page.listeners.delete(listener);
  }
}));
vi.mock('$lib/api/services/health', () => ({
  getHealth: async () => {
    checks.push(Date.now() / 1000);
    return { status: 'ok' };
  }
}));

function show(hidden: boolean) {
  page.hidden = hidden;
  for (const listener of page.listeners) listener();
}

describe('paused while the window is hidden', () => {
  beforeEach(() => {
    vi.resetModules();
    vi.useFakeTimers();
    vi.setSystemTime(0);
    vi.stubGlobal('window', globalThis);
    vi.stubGlobal('document', { hidden: false });
    page.hidden = false;
    page.listeners.clear();
    checks.length = 0;
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('health: no probe while hidden, one at once when shown, then every interval', async () => {
    const { startHealthMonitor } = await import('$lib/health/index.svelte');
    const stop = startHealthMonitor();
    await vi.advanceTimersByTimeAsync(5_000);
    show(true);
    await vi.advanceTimersByTimeAsync(30_000);
    show(false);
    await vi.advanceTimersByTimeAsync(10_000);
    stop();
    expect(checks).toEqual([0, 35, 40]);
    expect(page.listeners.size).toBe(0);
  });

  it('clock: stands still while hidden, set at once when shown', async () => {
    const { currentTime, startClock } = await import('./clock.svelte');
    const stop = startClock(5_000);
    await vi.advanceTimersByTimeAsync(5_000);
    expect(currentTime()).toBe(5_000);
    show(true);
    await vi.advanceTimersByTimeAsync(12_000);
    expect(currentTime()).toBe(5_000);
    show(false);
    expect(currentTime()).toBe(17_000);
    stop();
    expect(page.listeners.size).toBe(0);
  });
});
