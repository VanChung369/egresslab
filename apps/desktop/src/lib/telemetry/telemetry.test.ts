import { describe, expect, it } from 'vitest';
import type { MetricsSample, MetricsSeries } from '$lib/types/telemetry';
import { calculateRate, calculateTransfer, type TrafficSample } from './rates';
import { trafficPoints, transferredByEndpoint, type SeriesFilter } from './traffic';

const t0 = Date.parse('2026-12-05T10:00:00Z');
const iso = (seconds: number) => new Date(t0 + seconds * 1000).toISOString();

const at = (
  listener: string,
  seconds: number,
  sent: number,
  received: number,
  time = iso(seconds)
): TrafficSample => ({
  listener_id: listener,
  sampled_at: time,
  bytes_sent: sent,
  bytes_received: received
});

describe('rates', () => {
  // [case, previous, current, rate, transfer]
  const cases: [string, TrafficSample, TrafficSample, object | null, object | null][] = [
    [
      'one listener, 2 s apart',
      at('a', 0, 100, 1_000),
      at('a', 2, 300, 5_000),
      { upload: 100, download: 2_000 },
      { upload: 200, download: 4_000 }
    ],
    [
      'nothing moved',
      at('a', 0, 100, 1_000),
      at('a', 5, 100, 1_000),
      { upload: 0, download: 0 },
      { upload: 0, download: 0 }
    ],
    ['a new listener', at('a', 0, 100, 1_000), at('b', 2, 300, 5_000), null, null],
    ['no time between the samples', at('a', 2, 100, 1_000), at('a', 2, 300, 5_000), null, null],
    ['samples out of order', at('a', 3, 100, 1_000), at('a', 2, 300, 5_000), null, null],
    ['sent went down', at('a', 0, 300, 1_000), at('a', 2, 100, 5_000), null, null],
    ['received went down', at('a', 0, 100, 5_000), at('a', 2, 300, 1_000), null, null],
    ['an unreadable time', at('a', 0, 100, 1_000), at('a', 2, 300, 5_000, 'soon'), null, null]
  ];

  it.each(cases)('%s', (_, previous, current, rate, transfer) => {
    expect(calculateRate(previous, current)).toEqual(rate);
    expect(calculateTransfer(previous, current)).toEqual(transfer);
  });
});

const sample = (seconds: number, sent: number, received: number): MetricsSample => ({
  sampled_at: iso(seconds),
  active_connections: 0,
  accepted: 0,
  failures: 0,
  bytes_sent: sent,
  bytes_received: received
});

const series = (
  listener: string,
  endpoint: string,
  started: number,
  samples: MetricsSample[],
  protocol = 'socks5'
): MetricsSeries => ({
  listener_id: listener,
  endpoint_id: endpoint,
  profile_id: 'p1',
  protocol,
  started_at: iso(started),
  samples
});

describe('trafficPoints', () => {
  // Resolution 2 s: samples each second fall two to a slot, and the slot keeps its last one.
  const fast = series('a', 'e1', -10, [
    sample(0, 0, 0),
    sample(1, 10, 100),
    sample(2, 20, 200),
    sample(3, 40, 400),
    sample(4, 50, 500),
    sample(5, 60, 600)
  ]);
  const slow = series(
    'b',
    'e2',
    -10,
    [sample(1, 0, 0), sample(3, 20, 20), sample(5, 40, 40)],
    'http-connect'
  );
  // Counters going down within one series (never in a real one) give no rate for that step.
  const reset = series('c', 'e3', -10, [sample(0, 100, 100), sample(2, 0, 0), sample(4, 2, 2)]);

  const cases: [string, MetricsSeries[], SeriesFilter | undefined, object[]][] = [
    [
      'one series, the last sample of each slot',
      [fast],
      undefined,
      [
        { at: t0 + 2000, upload: 15, download: 150 },
        { at: t0 + 4000, upload: 10, download: 100 }
      ]
    ],
    [
      'two series summed per slot',
      [fast, slow],
      undefined,
      [
        { at: t0 + 2000, upload: 25, download: 160 },
        { at: t0 + 4000, upload: 20, download: 110 }
      ]
    ],
    [
      'a filter keeps one series',
      [fast, slow],
      (item) => item.protocol === 'http-connect',
      [
        { at: t0 + 2000, upload: 10, download: 10 },
        { at: t0 + 4000, upload: 10, download: 10 }
      ]
    ],
    ['a counter going down', [reset], undefined, [{ at: t0 + 4000, upload: 1, download: 1 }]],
    ['a single sample', [series('d', 'e4', 0, [sample(0, 5, 5)])], undefined, []],
    ['nothing', [], undefined, []]
  ];

  it.each(cases)('%s', (_, input, include, points) => {
    expect(trafficPoints(input, 2, include)).toEqual(points);
  });
});

describe('transferredByEndpoint', () => {
  const rangeStart = t0;

  // [case, series, filter, bytes per endpoint]
  const cases: [string, MetricsSeries[], SeriesFilter | undefined, Record<string, object>][] = [
    [
      'started before the range: only what moved between samples',
      [series('a', 'e1', -60, [sample(0, 1_000, 5_000), sample(60, 1_500, 8_000)])],
      undefined,
      { e1: { upload: 500, download: 3_000 } }
    ],
    [
      'started inside the range: its first sample counts too',
      [series('a', 'e1', 10, [sample(11, 100, 1_000), sample(70, 500, 9_000)])],
      undefined,
      { e1: { upload: 500, download: 9_000 } }
    ],
    [
      'started at the range start counts as inside',
      [series('a', 'e1', 0, [sample(1, 7, 70)])],
      undefined,
      { e1: { upload: 7, download: 70 } }
    ],
    [
      'restarted in the range: both listeners, never across them',
      [
        series('a', 'e1', -60, [sample(0, 1_000, 1_000), sample(30, 1_200, 1_400)]),
        series('b', 'e1', 40, [sample(41, 10, 20), sample(60, 30, 50)])
      ],
      undefined,
      { e1: { upload: 230, download: 450 } }
    ],
    [
      'a counter going down skips that step',
      [series('a', 'e1', -60, [sample(0, 100, 100), sample(10, 50, 50), sample(20, 70, 90)])],
      undefined,
      { e1: { upload: 20, download: 40 } }
    ],
    [
      'a series with no samples still names its endpoint',
      [series('a', 'e1', 10, [])],
      undefined,
      { e1: { upload: 0, download: 0 } }
    ],
    [
      'a filtered-out series is left out',
      [
        series('a', 'e1', -60, [sample(0, 0, 0), sample(10, 5, 5)]),
        series('b', 'e2', -60, [sample(0, 0, 0), sample(10, 9, 9)], 'http-connect')
      ],
      (item) => item.protocol === 'socks5',
      { e1: { upload: 5, download: 5 } }
    ]
  ];

  it.each(cases)('%s', (_, input, include, expected) => {
    expect(Object.fromEntries(transferredByEndpoint(input, rangeStart, include))).toEqual(expected);
  });
});
