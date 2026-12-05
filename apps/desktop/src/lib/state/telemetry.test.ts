import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const reads = vi.hoisted(() => [] as string[]);
const page = vi.hoisted(() => ({ hidden: false }));

vi.mock('./visibility', () => ({ pageHidden: () => page.hidden }));

vi.mock('$lib/api/services/telemetry', () => ({
  getMetricsHistory: async () => {
    reads.push(`${Date.now()} seed`);
    return { window_s: 180, resolution_s: 2, omitted: 0, series: [] };
  },
  getMetrics: async () => {
    reads.push(`${Date.now()} poll`);
    return { sampled_at: new Date().toISOString(), items: [] };
  }
}));

describe('live telemetry subscribers', () => {
  beforeEach(() => {
    vi.resetModules();
    vi.useFakeTimers();
    vi.setSystemTime(0);
    vi.stubGlobal('window', globalThis);
    vi.stubGlobal('document', { hidden: false });
    reads.length = 0;
    page.hidden = false;
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  // [case, steps as 'ms action screen interval', reads up to 6 s]. Steps at the same ms run in one
  // flush, as a screen swap does. hide and show stand for the window (minimised or not).
  const cases: [string, string[], string[]][] = [
    [
      'one screen: the seed, then a read per interval',
      ['0 start a 2000'],
      ['0 seed', '2000 poll', '4000 poll', '6000 poll']
    ],
    [
      'a swap in one flush keeps the series, at the new screen interval',
      ['0 start a 2000', '3000 stop a', '3000 start b 1000'],
      ['0 seed', '2000 poll', '4000 poll', '5000 poll', '6000 poll']
    ],
    [
      'the last screen gone: nothing read, and the next one seeds again',
      ['0 start a 2000', '3000 stop a', '3500 start b 2000'],
      ['0 seed', '2000 poll', '3500 seed', '5500 poll']
    ],
    [
      'two screens: the faster interval, then the other once it leaves',
      ['0 start a 5000', '0 start b 1000', '2500 stop b'],
      ['0 seed', '1000 poll', '2000 poll']
    ],
    [
      'retime: the new interval from then on',
      ['0 start a 2000', '1000 retime a 1500'],
      ['0 seed', '2500 poll', '4000 poll', '5500 poll']
    ],
    [
      'a stopped handle: stopping or retiming it again changes nothing',
      ['0 start a 2000', '0 start b 1000', '500 stop b', '500 stop b', '500 retime b 100'],
      ['0 seed', '2500 poll', '4500 poll']
    ],
    [
      'hidden: nothing read; the first tick shown again seeds again',
      ['0 start a 2000', '1000 hide', '4500 show'],
      ['0 seed', '6000 seed']
    ],
    [
      'hidden between two ticks: no tick skipped, the seed kept',
      ['0 start a 2000', '2500 hide', '3500 show'],
      ['0 seed', '2000 poll', '4000 poll', '6000 poll']
    ]
  ];

  it.each(cases)('%s', async (_, steps, expected) => {
    const { startLiveTelemetry } = await import('./telemetry.svelte');
    const handles = new Map<string, ReturnType<typeof startLiveTelemetry>>();
    for (const step of steps) {
      const [at, action, screen, interval] = step.split(' ');
      const wait = Number(at) - Date.now();
      if (wait > 0) await vi.advanceTimersByTimeAsync(wait);
      if (action === 'start') handles.set(screen, startLiveTelemetry(Number(interval)));
      else if (action === 'retime') handles.get(screen)?.retime(Number(interval));
      else if (action === 'hide' || action === 'show') page.hidden = action === 'hide';
      else handles.get(screen)?.stop();
    }
    await vi.advanceTimersByTimeAsync(6000 - Date.now());
    expect(reads).toEqual(expected);
  });
});
