import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiConfig } from '$lib/api/config';
import { replies } from '$lib/api/schemas/replies.fixture';
import type { DashboardView, Incident } from '$lib/types/dashboard';

const now = Date.parse('2026-12-09T10:00:00Z');
const reads = vi.hoisted(() => [] as string[]);

vi.mock('./clock.svelte', () => ({ currentTime: () => now }));
vi.mock('$lib/state/visibility', () => ({
  pageHidden: () => false,
  onVisibilityChange: () => () => {}
}));
vi.mock('$lib/api/services/dashboard', () => ({
  getDashboard: async () => {
    reads.push(`dashboard ${Date.now() / 1000}`);
    return replies.dashboard;
  }
}));
vi.mock('$lib/api/services/events', () => ({
  getEvents: async () => {
    reads.push(`events ${Date.now() / 1000}`);
    return replies.events;
  }
}));

const ago = (ms: number) => new Date(now - ms).toISOString();

const routeWarning: Incident = { level: 'warning', code: 'route.degraded', profile_id: 'p1' };
const endpointError: Incident = {
  level: 'error',
  code: 'endpoint.faulted',
  endpoint_id: 'e1',
  error_code: 'ENDPOINT_FAILED'
};

function view(observedMsAgo: number | null, incidents: Incident[] = []): DashboardView {
  const { error_code: _, observed_at: __, ...rest } = replies.dashboard as DashboardView;
  return {
    ...rest,
    ...(observedMsAgo === null ? {} : { observed_at: ago(observedMsAgo) }),
    incidents
  };
}

describe('top bar health', () => {
  const reachable = { controllerUnavailable: false, runtimesRead: true, trustedRuntimes: 1 };

  const cases: [string, Parameters<typeof import('./top-bar').topBarHealth>[0], string, string][] =
    [
      ['no dashboard read yet', { ...reachable, view: null }, 'neutral', 'app.healthUnknown'],
      [
        'a stale routes read',
        { ...reachable, view: view(apiConfig.routeStaleMs + 1) },
        'neutral',
        'app.healthUnknown'
      ],
      [
        'routes never read past startup',
        { ...reachable, view: view(null) },
        'neutral',
        'app.healthUnknown'
      ],
      [
        'a fresh read without incidents',
        { ...reachable, view: view(0) },
        'success',
        'app.allRoutesVerified'
      ],
      [
        'a fresh route warning',
        { ...reachable, view: view(0, [routeWarning]) },
        'warning',
        'app.warningCount'
      ],
      [
        'a stale route warning is not claimed',
        { ...reachable, view: view(apiConfig.routeStaleMs + 1, [routeWarning]) },
        'neutral',
        'app.healthUnknown'
      ],
      [
        'an endpoint error counts on a stale read',
        { ...reachable, view: view(apiConfig.routeStaleMs + 1, [endpointError]) },
        'critical',
        'app.degradedIncidents'
      ],
      [
        'the controller unreachable',
        { ...reachable, controllerUnavailable: true, view: view(0) },
        'critical',
        'app.controllerUnavailable'
      ],
      [
        'runtimes not read yet',
        { ...reachable, runtimesRead: false, view: view(0) },
        'neutral',
        'app.healthUnknown'
      ],
      [
        'no runtime trusted',
        { ...reachable, trustedRuntimes: 0, view: view(0) },
        'warning',
        'app.setupRequired'
      ]
    ];

  it.each(cases)('%s', async (_, input, tone, key) => {
    const { topBarHealth } = await import('./top-bar');
    const health = topBarHealth(input);
    expect(health.tone).toBe(tone);
    expect(health.key).toBe(key);
  });

  it('counts the incidents it shows', async () => {
    const { topBarHealth } = await import('./top-bar');
    const health = topBarHealth({ ...reachable, view: view(0, [routeWarning, endpointError]) });
    expect(health).toEqual({ tone: 'critical', key: 'app.degradedIncidents', count: 2 });
  });
});

describe('alerts', () => {
  const cases: [string, DashboardView | null, boolean][] = [
    ['no dashboard read', null, false],
    ['routes never read', view(null), false],
    ['a stale routes read', view(apiConfig.routeStaleMs + 1), false],
    ['a fresh routes read', view(0), true]
  ];

  it.each(cases)('all clear is claimed only on a fresh routes read: %s', async (_, read, known) => {
    const { routeHealthKnown } = await import('./top-bar');
    expect(routeHealthKnown(read)).toBe(known);
  });
});

describe('top bar polling', () => {
  beforeEach(() => {
    vi.resetModules();
    vi.useFakeTimers();
    vi.setSystemTime(0);
    vi.stubGlobal('window', globalThis);
    reads.length = 0;
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('reads the dashboard and the events on every screen, each on its own interval', async () => {
    const { startTopBarPolling } = await import('./top-bar');
    const { dashboard } = await import('./observability.svelte');
    const { eventsState } = await import('./events.svelte');
    const stop = startTopBarPolling();
    await vi.advanceTimersByTimeAsync(apiConfig.snapshotPollMs);
    stop();
    await vi.advanceTimersByTimeAsync(apiConfig.snapshotPollMs * 2);

    const at = (name: string) =>
      reads.filter((read) => read.startsWith(name)).map((read) => Number(read.split(' ')[1]));
    const every = (ms: number) =>
      Array.from(
        { length: Math.floor(apiConfig.snapshotPollMs / ms) + 1 },
        (_, i) => (i * ms) / 1000
      );
    expect(at('dashboard')).toEqual(every(apiConfig.snapshotPollMs));
    expect(at('events')).toEqual(every(apiConfig.eventsPollMs));
    expect(dashboard.state.view).not.toBeNull();
    expect(eventsState().loaded).toBe(true);
  });
});
