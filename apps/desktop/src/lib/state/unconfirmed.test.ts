import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '$lib/api/errors';
import { dismissUnconfirmed, settle, unconfirmed } from './unconfirmed.svelte';

const unsynced = () => new ApiError('STATE_UNSYNCED', 'saved, not confirmed', 500);

describe('settle', () => {
  beforeEach(dismissUnconfirmed);

  it('refreshes after a committed change and returns its value', async () => {
    const refresh = vi.fn(async () => undefined);
    expect(await settle(async () => 'made', refresh)).toBe('made');
    expect([refresh.mock.calls.length, unconfirmed.shown]).toEqual([1, false]);
  });

  it('counts an unconfirmed change as made, warned before the refresh, sent once', async () => {
    const change = vi.fn(async () => {
      throw unsynced();
    });
    const warnedFirst: boolean[] = [];
    const refresh = vi.fn(async () => {
      warnedFirst.push(unconfirmed.shown);
    });
    expect(await settle(change, refresh)).toBeUndefined();
    expect([change.mock.calls.length, warnedFirst, unconfirmed.shown]).toEqual([1, [true], true]);
  });

  it('keeps an unconfirmed change made when the refresh after it fails', async () => {
    const refresh = async () => {
      throw new Error('read failed');
    };
    await expect(settle(async () => Promise.reject(unsynced()), refresh)).resolves.toBeUndefined();
    expect(unconfirmed.shown).toBe(true);
  });

  it('passes any other refusal on without refreshing or warning', async () => {
    const refusal = new ApiError('INTERNAL_ERROR', 'not saved', 500);
    const refresh = vi.fn(async () => undefined);
    await expect(settle(async () => Promise.reject(refusal), refresh)).rejects.toBe(refusal);
    expect([refresh.mock.calls.length, unconfirmed.shown]).toEqual([0, false]);
  });
});
