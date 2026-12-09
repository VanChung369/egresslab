import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { hideLater, shownSecretMs } from './secrets';

describe('a shown secret', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal('window', globalThis);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('hides again after the timeout', () => {
    const hide = vi.fn();
    hideLater(hide);
    vi.advanceTimersByTime(shownSecretMs - 1);
    expect(hide).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(hide).toHaveBeenCalledOnce();
  });

  it('hidden earlier by hand, nothing more happens', () => {
    const hide = vi.fn();
    const cancel = hideLater(hide);
    cancel();
    vi.advanceTimersByTime(shownSecretMs);
    expect(hide).not.toHaveBeenCalled();
  });
});
