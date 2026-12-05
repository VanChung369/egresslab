import { describe, expect, it, vi } from 'vitest';
import { apiConfig } from '$lib/api/config';
import { routesPending, routesReadFresh } from './freshness';

const now = Date.parse('2026-12-05T10:00:00Z');
vi.mock('./clock.svelte', () => ({ currentTime: () => now }));

const ago = (ms: number) => new Date(now - ms).toISOString();

describe('routesReadFresh', () => {
  const cases: [string, Parameters<typeof routesReadFresh>[0], boolean][] = [
    ['read just now', { observed_at: ago(0) }, true],
    ['read exactly at the limit', { observed_at: ago(apiConfig.routeStaleMs) }, true],
    ['read past the limit', { observed_at: ago(apiConfig.routeStaleMs + 1) }, false],
    ['read with an error', { observed_at: ago(0), error_code: 'ROUTES_UNREAD' }, false],
    ['never read', {}, false],
    ['no view', null, false],
    ['no view yet', undefined, false],
    // A controller clock ahead of this one is not held against it.
    ['read in the future', { observed_at: ago(-5_000) }, true]
  ];

  it.each(cases)('%s', (_, view, fresh) => {
    expect(routesReadFresh(view)).toBe(fresh);
  });
});

describe('routesPending', () => {
  const started = (ms: number) => now - ms;
  const cases: [string, Parameters<typeof routesPending>[0], number, boolean][] = [
    ['never read, app just opened', {}, started(0), true],
    [
      'never read, just inside the startup window',
      {},
      started(apiConfig.startupRefreshMs - 1),
      true
    ],
    ['never read, startup window over', {}, started(apiConfig.startupRefreshMs), false],
    ['read once', { observed_at: ago(0) }, started(0), false],
    ['read failed', { error_code: 'RUNTIME_UNAVAILABLE' }, started(0), false],
    ['no view', null, started(0), false]
  ];

  it.each(cases)('%s', (_, view, startedAt, pending) => {
    expect(routesPending(view, startedAt)).toBe(pending);
  });
});
