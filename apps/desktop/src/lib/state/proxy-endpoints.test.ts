import { describe, expect, it, vi } from 'vitest';
import { ApiError } from '$lib/api/errors';

const refusals: ApiError[] = [];

vi.mock('$lib/api/services/proxy-endpoints', () => ({
  createProxyEndpoint: async () => undefined,
  getEndpointStatus: async () => ({ items: [] }),
  deleteProxyEndpoint: async () => {
    const refusal = refusals.shift();
    if (refusal) throw refusal;
  }
}));

const { endpointServedElsewhere, removeProxyEndpoint } = await import('./proxy-endpoints.svelte');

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
