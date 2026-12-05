import { describe, expect, it } from 'vitest';
import { health, type Health } from '$lib/types/topology';
import {
  clockTime,
  eventComponent,
  eventText,
  incidentText,
  sameDay,
  shortDate,
  subjectText,
  timeWithMilliseconds,
  worstHealth
} from './observability';
import { bytesText } from './presentation';

// The tests run in UTC (vite.config.ts) and the app's locale is en without a window.
describe('observability helpers', () => {
  const { ok, warn, crit, idle } = health;

  const worst: [Health[], Health | undefined, Health][] = [
    [[], undefined, idle],
    [[], ok, ok],
    [[ok, ok], undefined, ok],
    [[ok, idle], undefined, idle],
    [[idle, warn, ok], undefined, warn],
    [[warn, crit, ok], undefined, crit]
  ];

  it.each(worst)('worstHealth(%o, %s) is %s', (values, fallback, expected) => {
    expect(worstHealth(values, fallback)).toBe(expected);
  });

  const sizes: [number, string][] = [
    [999, '999 B'],
    [1000, '1 kB'],
    [1536, '1.5 kB'],
    [999_499, '999 kB'],
    [999_500, '1 MB'],
    [999_999, '1 MB'],
    [999.6, '1 kB'],
    [99_960, '100 kB'],
    [2_500_000, '2.5 MB'],
    [3e12, '3 TB']
  ];

  it.each(sizes)('bytesText(%d) is %s', (bytes, expected) => {
    expect(bytesText(bytes, 'en')).toBe(expected);
  });

  // [helper, input, text]
  const texts: [string, () => string | undefined, string | undefined][] = [
    ['eventComponent', () => eventComponent('route.attention'), 'route'],
    ['eventComponent', () => eventComponent('controller.started'), 'controller'],
    ['eventComponent', () => eventComponent('mystery.code'), undefined],
    ['eventComponent', () => eventComponent(''), undefined],
    [
      'eventText of an operation',
      () => eventText('operation.check_connection.succeeded'),
      'Check connection: Succeeded'
    ],
    [
      'eventText of an unknown operation kind',
      () => eventText('operation.reboot.succeeded'),
      'operation.reboot.succeeded'
    ],
    [
      'eventText of an operation code with an extra part',
      () => eventText('operation.check_connection.succeeded.late'),
      'operation.check_connection.succeeded.late'
    ],
    ['eventText of a known code', () => eventText('route.attention'), 'Route needs attention'],
    ['eventText of an endpoint delete', () => eventText('endpoint.deleted'), 'Endpoint deleted'],
    ['eventText of an unknown code', () => eventText('mystery.code'), 'mystery.code'],
    ['incidentText of its own code', () => incidentText('endpoint.faulted'), 'Endpoint faulted'],
    [
      'incidentText falling back to the event',
      () => incidentText('route.attention'),
      'Route needs attention'
    ],
    ['incidentText of an unknown code', () => incidentText('mystery.code'), 'mystery.code'],
    // Nothing is loaded, so each name falls back to its ID; the order is what is checked.
    [
      'subjectText prefers the endpoint',
      () => subjectText({ endpoint_id: 'e1', profile_id: 'p1', runtime_id: 'rt1' }),
      'e1'
    ],
    [
      'subjectText then the profile',
      () => subjectText({ profile_id: 'p1', runtime_id: 'rt1' }),
      'p1'
    ],
    ['subjectText then the runtime', () => subjectText({ runtime_id: 'rt1' }), 'rt1'],
    ['subjectText of nothing', () => subjectText({}), undefined],
    ['clockTime', () => clockTime('2026-12-05T09:05:07.250Z'), '09:05:07'],
    ['clockTime of a number', () => clockTime(Date.parse('2026-12-05T23:59:00Z')), '23:59:00'],
    ['clockTime without seconds', () => clockTime('2026-12-05T09:05:07Z', false), '09:05'],
    [
      'timeWithMilliseconds',
      () => timeWithMilliseconds('2026-12-05T09:05:07.025Z'),
      '09:05:07.025'
    ],
    ['shortDate', () => shortDate('2026-01-02T09:05:07Z'), '01/02']
  ];

  it.each(texts)('%s', (_, run, expected) => {
    expect(run()).toBe(expected);
  });

  const now = Date.parse('2026-12-05T12:00:00Z');
  const days: [string, boolean][] = [
    ['2026-12-05T00:00:00Z', true],
    ['2026-12-05T23:59:59.999Z', true],
    ['2026-12-04T23:59:59.999Z', false],
    ['2025-12-05T12:00:00Z', false]
  ];

  it.each(days)('sameDay(%s) is %s', (value, expected) => {
    expect(sameDay(value, now)).toBe(expected);
  });
});
