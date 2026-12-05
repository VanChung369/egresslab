import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { startPolling } from './polling';

class FakeDocument extends EventTarget {
  hidden = false;
  show(hidden: boolean) {
    this.hidden = hidden;
    this.dispatchEvent(new Event('visibilitychange'));
  }
}

describe('startPolling', () => {
  let page: FakeDocument;

  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(0);
    page = new FakeDocument();
    vi.stubGlobal('window', globalThis);
    vi.stubGlobal('document', page);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  // [case, hidden at the start, changes as 'second change', reads as seconds (q: quiet)]
  const cases: [string, boolean, string, string[]][] = [
    ['shown throughout', false, '', ['0', '15q', '30q', '45q']],
    ['hidden past a read: it runs on return', false, '5 hide, 40 show', ['0', '40q', '55q']],
    ['hidden between reads: no extra read', false, '5 hide, 10 show', ['0', '15q', '30q', '45q']],
    ['shown again at the due time', false, '5 hide, 15 show', ['0', '15q', '30q', '45q']],
    ['hidden from the start: the first read only', true, '50 show', ['0', '50q']],
    ['stopped: nothing more, shown or not', false, '20 stop, 25 hide, 30 show', ['0', '15q']]
  ];

  it.each(cases)('%s', async (_, hidden, changes, expected) => {
    page.hidden = hidden;
    const reads: string[] = [];
    const stop = startPolling(async (quiet) => {
      reads.push(`${Date.now() / 1000}${quiet ? 'q' : ''}`);
    }, 15_000);

    let now = 0;
    for (const step of changes ? changes.split(', ') : []) {
      const [at, change] = step.split(' ');
      await vi.advanceTimersByTimeAsync(Number(at) * 1000 - now);
      now = Number(at) * 1000;
      if (change === 'stop') stop();
      else page.show(change === 'hide');
    }
    await vi.advanceTimersByTimeAsync(59_000 - now);
    stop();
    expect(reads).toEqual(expected);
  });
});
