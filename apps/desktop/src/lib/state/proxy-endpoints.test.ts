import { describe, expect, it, vi } from 'vitest';
import { ApiError } from '$lib/api/errors';

const refusals: ApiError[] = [];
const calls = { create: 0, delete: 0, reads: 0 };

vi.mock('$lib/api/services/proxy-endpoints', () => ({
  createProxyEndpoint: async () => {
    calls.create++;
    const refusal = refusals.shift();
    if (refusal) throw refusal;
  },
  getEndpointStatus: async () => {
    calls.reads++;
    return { items: [] };
  },
  deleteProxyEndpoint: async () => {
    calls.delete++;
    const refusal = refusals.shift();
    if (refusal) throw refusal;
  }
}));

const { addProxyEndpoint, endpointServedElsewhere, removeProxyEndpoint } =
  await import('./proxy-endpoints.svelte');
const { dismissUnconfirmed, unconfirmed } = await import('./unconfirmed.svelte');

async function refusalOf(refusal: ApiError | undefined): Promise<ApiError | null> {
  if (refusal) refusals.push(refusal);
  try {
    await removeProxyEndpoint('proxy_000000000000000a');
    return null;
  } catch (error) {
    return error as ApiError;
  }
}

describe('removeProxyEndpoint', () => {
  it('names a conflict as another process serving the endpoint', async () => {
    const error = await refusalOf(new ApiError('CONFLICT', 'conflict: served', 409));
    expect([error?.code, error?.status]).toEqual([endpointServedElsewhere, 409]);
  });

  it('passes other refusals on as they are', async () => {
    const active = new ApiError('ENDPOINT_ACTIVE', 'active', 409);
    expect(await refusalOf(active)).toBe(active);
  });

  it('deletes without a refusal', async () => {
    expect(await refusalOf(undefined)).toBeNull();
  });
});

describe('an unconfirmed endpoint change', () => {
  const draft = {
    name: 'Local',
    protocol: 'socks5',
    profile_id: 'profile_000000000000000a',
    port: 1080
  } as const;

  for (const [name, change] of [
    ['delete', () => removeProxyEndpoint('proxy_000000000000000a')],
    ['create', () => addProxyEndpoint(draft)]
  ] as const) {
    it(`${name}: sent once, refreshed and warned, never thrown`, async () => {
      dismissUnconfirmed();
      const before = { ...calls };
      refusals.push(new ApiError('STATE_UNSYNCED', 'saved, not confirmed', 500));
      await expect(change()).resolves.toBeUndefined();
      expect([
        calls.create + calls.delete - before.create - before.delete,
        calls.reads > before.reads,
        unconfirmed.shown
      ]).toEqual([1, true, true]);
    });

    it(`${name}: a failed save still throws and warns nothing`, async () => {
      dismissUnconfirmed();
      refusals.push(new ApiError('INTERNAL_ERROR', 'not saved', 500));
      await expect(change()).rejects.toMatchObject({ code: 'INTERNAL_ERROR' });
      expect(unconfirmed.shown).toBe(false);
    });
  }
});
