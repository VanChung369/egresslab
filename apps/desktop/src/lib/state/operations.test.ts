import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiConfig } from '$lib/api/config';
import { replies } from '$lib/api/schemas/replies.fixture';
import type { ApiRequest, ApiResponse } from '$lib/api/transport/types';
import type { Operation } from '$lib/types/operations';

const transport = vi.hoisted(() => ({
  answers: new Map<string, ApiResponse | (() => ApiResponse)>(),
  calls: [] as string[]
}));

vi.mock('$lib/api/transport', () => ({
  currentTransport: () => async (request: ApiRequest) => {
    const key = `${request.method} ${request.path}`;
    transport.calls.push(key);
    const answer = transport.answers.get(key);
    if (answer === undefined) throw new Error(`unexpected ${key}`);
    return typeof answer === 'function' ? answer() : answer;
  }
}));

const ok = (body: unknown): ApiResponse => ({ status: 200, body });

const ended = '2026-12-09T10:00:05Z';
const before = '2026-12-09T10:00:00Z';

function op(overrides: Partial<Operation>): Operation {
  const { error_code: _, ...base } = replies.operation as Operation;
  return { ...base, ...overrides };
}

const running = (o: Partial<Operation>) => op({ status: 'running', completed_at: undefined, ...o });

function answerReads() {
  const routes = { ...replies.routes, error_code: undefined, observed_at: before };
  for (const [path, body] of [
    ['/runtime-config', replies.runtimeConfig],
    ['/runtime-status', { ...replies.runtimeStatus, observed_at: before }],
    ['/profiles?limit=200&offset=0', { items: [replies.profile] }],
    ['/routes', routes],
    ['/endpoint-status', { ...replies.endpointStatus, observed_at: before }]
  ] as const)
    transport.answers.set(`GET ${path}`, ok(body));
}

describe('operations', () => {
  beforeEach(() => {
    vi.resetModules();
    vi.useFakeTimers();
    vi.setSystemTime(Date.parse(ended));
    vi.stubGlobal('window', globalThis);
    transport.answers.clear();
    transport.calls.length = 0;
    answerReads();
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('a finished recovery locks no action while its reads settle', async () => {
    const recovery = { kind: 'recover_profile' as const, profile_id: 'p1', id: 'rec1' };
    transport.answers.set('GET /operations', ok({ items: [running(recovery)] }));
    const operations = await import('./operations.svelte');
    await operations.refreshOperations();
    expect(operations.mutationsLocked()).toBe(false);

    transport.answers.set(
      'GET /operations',
      ok({ items: [op({ ...recovery, status: 'succeeded', completed_at: ended })] })
    );
    await operations.refreshOperations();
    expect(operations.operationsState().settling).toBe(false);
    expect(operations.mutationsLocked()).toBe(false);
    await vi.advanceTimersByTimeAsync(0);
    expect(operations.routeSettling('p1')).toBe(true);
  });

  it('a finished user operation still locks while its reads settle', async () => {
    const stop = { kind: 'stop_endpoint' as const, id: 'stop1' };
    transport.answers.set('GET /operations', ok({ items: [running(stop)] }));
    const operations = await import('./operations.svelte');
    await operations.refreshOperations();
    transport.answers.set(
      'GET /operations',
      ok({ items: [op({ ...stop, status: 'succeeded', completed_at: ended })] })
    );
    await operations.refreshOperations();
    expect(operations.operationsState().settling).toBe(true);
  });

  it('waiting for a submitted operation reads it once per interval', async () => {
    const check = { kind: 'check_connection' as const, id: 'chk1' };
    transport.answers.set('POST /operations', ok(running(check)));
    let reads = 0;
    transport.answers.set('GET /operations/chk1', () => {
      reads += 1;
      return ok(reads < 3 ? running(check) : op({ ...check, status: 'succeeded' }));
    });
    transport.answers.set('GET /operations', ok({ items: [] }));
    const operations = await import('./operations.svelte');

    const submitted = await operations.submit({
      kind: 'check_connection',
      endpoint_id: 'e1',
      check_url: apiConfig.connectionCheckUrl
    });
    const result = operations.waitForOperation(submitted, new AbortController().signal);
    await vi.advanceTimersByTimeAsync(apiConfig.operationPollMs);
    expect(reads).toBe(1);
    await vi.advanceTimersByTimeAsync(apiConfig.operationPollMs * 2);
    expect(reads).toBe(3);
    expect((await result).status).toBe('succeeded');
  });

  it('a wait still ends when another operation is followed meanwhile', async () => {
    const check = { kind: 'check_connection' as const, id: 'chk3' };
    const other = { kind: 'stop_endpoint' as const, id: 'stop3' };
    transport.answers.set('POST /operations', ok(running(check)));
    let reads = 0;
    transport.answers.set('GET /operations/chk3', () => {
      reads += 1;
      return ok(reads < 3 ? running(check) : op({ ...check, status: 'succeeded' }));
    });
    transport.answers.set('GET /operations/stop3', ok(running(other)));
    transport.answers.set('GET /operations', ok({ items: [running(other), running(check)] }));
    const operations = await import('./operations.svelte');
    const submitted = await operations.submit({
      kind: 'check_connection',
      endpoint_id: 'e1',
      check_url: apiConfig.connectionCheckUrl
    });
    const result = operations.waitForOperation(submitted, new AbortController().signal);
    await operations.refreshOperations();
    await vi.advanceTimersByTimeAsync(apiConfig.operationPollMs * 3);
    expect(reads).toBe(3);
    expect((await result).status).toBe('succeeded');
  });

  it('a wait ends when it is aborted or the operation can no longer be read', async () => {
    const check = { kind: 'check_connection' as const, id: 'chk2' };
    transport.answers.set('POST /operations', ok(running(check)));
    transport.answers.set('GET /operations/chk2', ok(running(check)));
    const operations = await import('./operations.svelte');
    const submitted = await operations.submit({
      kind: 'check_connection',
      endpoint_id: 'e1',
      check_url: apiConfig.connectionCheckUrl
    });

    const aborted = new AbortController();
    const first = operations.waitForOperation(submitted, aborted.signal);
    const firstOutcome = first.catch((error: unknown) => error);
    aborted.abort();
    expect(await firstOutcome).toBe(aborted.signal.reason);

    const second = operations
      .waitForOperation(submitted, new AbortController().signal)
      .catch((error: unknown) => error);
    transport.answers.set('GET /operations/chk2', {
      status: 404,
      body: { error: { code: 'OPERATION_NOT_FOUND', message: '' } }
    });
    await vi.advanceTimersByTimeAsync(apiConfig.operationPollMs);
    expect(await second).toMatchObject({ code: 'OPERATION_NOT_FOUND' });
  });
});
