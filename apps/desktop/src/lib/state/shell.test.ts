import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiConfig } from '$lib/api/config';
import { clientErrorCodes } from '$lib/api/errors';
import { replies } from '$lib/api/schemas/replies.fixture';
import type { ApiRequest, ApiResponse } from '$lib/api/transport/types';

type Answer = ApiResponse | Error | Promise<ApiResponse>;

const transport = vi.hoisted(() => ({
  answers: new Map<string, Answer>(),
  calls: [] as string[]
}));

vi.mock('$lib/api/transport', () => ({
  currentTransport: () => async (request: ApiRequest) => {
    transport.calls.push(request.path);
    const answer = transport.answers.get(request.path);
    if (answer === undefined) throw new Error(`unexpected ${request.path}`);
    if (answer instanceof Error) throw answer;
    return answer;
  }
}));

const ok = (body: unknown): ApiResponse => ({ status: 200, body });
const refused = (status: number, code: string): ApiResponse => ({
  status,
  body: { error: { code, message: '' } }
});

const own: Record<string, ApiResponse> = {
  '/runtime-config': ok(replies.runtimeConfig),
  '/runtime-status': ok(replies.runtimeStatus),
  '/profiles?limit=200&offset=0': ok({ items: [replies.profile] }),
  '/routes': ok(replies.routes),
  '/endpoint-status': ok(replies.endpointStatus),
  '/operations': ok(replies.operations)
};

const partNames: Record<string, string> = {
  runtime_config: '/runtime-config',
  runtime_status: '/runtime-status',
  profiles: '/profiles?limit=200&offset=0',
  routes: '/routes',
  endpoint_status: '/endpoint-status',
  operations: '/operations'
};

function snapshotOf(overrides: Record<string, ApiResponse> = {}): ApiResponse {
  const parts = Object.fromEntries(
    Object.entries(partNames).map(([name, path]) => [name, overrides[name] ?? own[path]])
  );
  return ok({ parts });
}

async function stores() {
  const [runtime, profiles, endpoints, operations, shell] = await Promise.all([
    import('./runtime.svelte'),
    import('./profiles.svelte'),
    import('./proxy-endpoints.svelte'),
    import('./operations.svelte'),
    import('./shell')
  ]);
  const state = () =>
    JSON.parse(
      JSON.stringify({
        runtime: runtime.runtimeState(),
        profiles: profiles.profilesState(),
        endpoints: endpoints.endpointsState(),
        operations: operations.operationsState()
      })
    );
  const ownReads = () =>
    Promise.all([
      runtime.refreshRuntimes(),
      profiles.refreshProfiles(),
      endpoints.refreshEndpoints(),
      operations.refreshOperations()
    ]);
  return { ...shell, runtime, profiles, endpoints, operations, state, ownReads };
}

describe('shell snapshot', () => {
  let expected: unknown;

  beforeEach(async () => {
    vi.resetModules();
    transport.calls.length = 0;
    transport.answers = new Map(Object.entries(own));
    const { ownReads, state } = await stores();
    await ownReads();
    expected = state();
    vi.resetModules();
    transport.calls.length = 0;
  });

  afterEach(() => {
    transport.answers.clear();
  });

  it('leaves every store as its own reads do, in one request', async () => {
    transport.answers.set('/shell-snapshot', snapshotOf());
    const { refreshShell, state } = await stores();
    await refreshShell();
    expect(state()).toEqual(expected);
    expect(transport.calls).toEqual(['/shell-snapshot']);
  });

  it('a part that fails fails its own store only', async () => {
    transport.answers.set(
      '/shell-snapshot',
      snapshotOf({ runtime_config: refused(503, 'RUNTIME_STATE_UNAVAILABLE') })
    );
    const { refreshShell, runtime, state } = await stores();
    await refreshShell();
    expect(runtime.runtimeState().configError?.code).toBe('RUNTIME_STATE_UNAVAILABLE');
    expect(runtime.runtimeState().config).toBeNull();
    const { runtime: got, ...rest } = state();
    const { runtime: want, ...others } = expected as typeof rest & { runtime: unknown };
    expect(rest).toEqual(others);
    expect(got.status).toEqual((want as typeof got).status);
    expect(transport.calls).toEqual(['/shell-snapshot']);
  });

  // [case, snapshot reply]
  const fallbacks: [string, ApiResponse][] = [
    ['refused by an older controller', refused(403, 'IPC_OPERATION_DENIED')],
    ['over the IPC limit', refused(500, 'IPC_REPLY_TOO_LARGE')],
    ['missing its parts', ok({ parts: {} })]
  ];

  it.each(fallbacks)('a snapshot %s leaves each store to its own reads', async (_, reply) => {
    transport.answers.set('/shell-snapshot', reply);
    const { refreshShell, state } = await stores();
    await refreshShell();
    expect(state()).toEqual(expected);
    expect(transport.calls[0]).toBe('/shell-snapshot');
    expect(transport.calls.slice(1).sort()).toEqual(Object.keys(own).sort());
  });

  it('a snapshot that does not reach the controller fails every store, and nothing more is sent', async () => {
    const { ApiError } = await import('$lib/api/errors');
    transport.answers.set('/shell-snapshot', new ApiError(clientErrorCodes.unreachable, '', 0));
    const { refreshShell, runtime, profiles, endpoints, operations } = await stores();
    await refreshShell();
    const codes = [
      runtime.runtimeState().configError?.code,
      runtime.runtimeState().statusError?.code,
      profiles.profilesState().profilesError?.code,
      profiles.profilesState().routesError?.code,
      endpoints.endpointsState().error?.code,
      operations.operationsState().error?.code
    ];
    expect(codes).toEqual(Array(6).fill(clientErrorCodes.unreachable));
    expect(transport.calls).toEqual(['/shell-snapshot']);
  });

  it('a store whose own read is running keeps that read, not the poll', async () => {
    let answer: (reply: ApiResponse) => void = () => {};
    transport.answers.set(
      '/endpoint-status',
      new Promise<ApiResponse>((resolve) => (answer = resolve))
    );
    transport.answers.set('/shell-snapshot', snapshotOf());
    const { refreshShell, endpoints, state } = await stores();
    const running = endpoints.refreshEndpoints();
    await refreshShell(true);
    const view = { ...replies.endpointStatus, items: [] };
    answer(ok(view));
    await running;
    expect(endpoints.endpointsState().view).toEqual(view);
    const { endpoints: _, ...rest } = state();
    const { endpoints: __, ...others } = expected as typeof rest & { endpoints: unknown };
    expect(rest).toEqual(others);
  });

  it('a part missing alone is read by its own store only', async () => {
    const reply = snapshotOf();
    delete (reply.body as { parts: Record<string, unknown> }).parts.operations;
    transport.answers.set('/shell-snapshot', reply);
    const { refreshShell, state } = await stores();
    await refreshShell();
    expect(state()).toEqual(expected);
    expect(transport.calls).toEqual(['/shell-snapshot', '/operations']);
  });

  // Tickets are taken when the snapshot is sent: a read asked for while it is in flight is newer,
  // and the snapshot's older answer must not overwrite it.
  it('a refresh asked for during the poll wins over the poll', async () => {
    let answer: (reply: ApiResponse) => void = () => {};
    transport.answers.set(
      '/shell-snapshot',
      new Promise<ApiResponse>((resolve) => (answer = resolve))
    );
    const view = { ...replies.endpointStatus, items: [] };
    transport.answers.set('/endpoint-status', ok(view));
    const { refreshShell, endpoints } = await stores();
    const poll = refreshShell();
    await endpoints.refreshEndpoints();
    answer(snapshotOf());
    await poll;
    expect(endpoints.endpointsState().view).toEqual(view);
  });

  // Requests run side by side, so an operation can end while a poll sent before it is in flight.
  it('an operation that ends during a poll is not shown running again', async () => {
    vi.useFakeTimers();
    vi.stubGlobal('window', globalThis);
    try {
      const [done] = replies.operations.items;
      const running = {
        ...done,
        status: 'running',
        error_code: undefined,
        completed_at: undefined
      };
      transport.answers.set('/operations', ok({ items: [running] }));
      const { refreshShell, operations } = await stores();
      await operations.refreshOperations();

      let answer: (reply: ApiResponse) => void = () => {};
      transport.answers.set(
        '/shell-snapshot',
        new Promise<ApiResponse>((resolve) => (answer = resolve))
      );
      const poll = refreshShell(true);

      transport.answers.set(`/operations/${done.id}`, ok(done));
      transport.answers.set('/operations', ok({ items: [done] }));
      await vi.advanceTimersByTimeAsync(apiConfig.operationPollMs);

      answer(snapshotOf({ operations: ok({ items: [running] }) }));
      await poll;
      expect(operations.operationsState().items.map((op) => op.status)).toEqual(['succeeded']);
    } finally {
      vi.useRealTimers();
      vi.unstubAllGlobals();
    }
  });

  it('waits for a route read after monitored connect, even when the settle loop is idle', async () => {
    vi.useFakeTimers();
    try {
      const ended = new Date();
      const before = new Date(ended.getTime() - 1000).toISOString();
      const [done] = replies.operations.items;
      transport.answers.set(
        '/operations',
        ok({
          items: [
            {
              ...done,
              profile_id: replies.profile.id,
              kind: 'connect_monitored_route',
              status: 'succeeded',
              completed_at: ended.toISOString()
            }
          ]
        })
      );
      const routeView = { ...replies.routes, error_code: undefined };
      transport.answers.set('/routes', ok({ ...routeView, observed_at: before }));
      const { profiles, operations } = await stores();
      await Promise.all([operations.refreshOperations(), profiles.refreshProfiles()]);
      expect(operations.operationsState().settling).toBe(false);
      expect(operations.routeSettling(replies.profile.id)).toBe(true);

      transport.answers.set('/routes', ok({ ...routeView, observed_at: ended.toISOString() }));
      await profiles.refreshProfiles();
      expect(operations.routeSettling(replies.profile.id)).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });

  it('more than one page of profiles: the whole list is read', async () => {
    const second = { ...replies.profile, id: 'p2', name: 'Home' };
    transport.answers.set(
      '/shell-snapshot',
      snapshotOf({ profiles: ok({ items: [replies.profile], next_offset: 1 }) })
    );
    transport.answers.set(
      '/profiles?limit=200&offset=0',
      ok({ items: [replies.profile], next_offset: 1 })
    );
    transport.answers.set('/profiles?limit=200&offset=1', ok({ items: [second] }));
    const { refreshShell, profiles } = await stores();
    await refreshShell();
    expect(profiles.profilesState().profiles.map((p) => p.id)).toEqual(['p1', 'p2']);
    expect(transport.calls).toEqual([
      '/shell-snapshot',
      '/profiles?limit=200&offset=0',
      '/profiles?limit=200&offset=1'
    ]);
  });
});
