import { describe, expect, it, vi } from 'vitest';
import { ApiError } from '$lib/api/errors';

const refusals: ApiError[] = [];
const calls = { mutations: 0, reads: 0 };
const profile = { id: 'profile_000000000000000a', name: 'Office' };

function mutate() {
  calls.mutations++;
  const refusal = refusals.shift();
  if (refusal) throw refusal;
  return profile;
}

vi.mock('$lib/api/services/profiles', () => ({
  createProfile: async () => mutate(),
  renameProfile: async () => mutate(),
  getProfiles: async () => {
    calls.reads++;
    return [];
  }
}));

vi.mock('$lib/api/services/routes', () => ({
  getRoutes: async () => ({ tunnels: [], reservations: [], leases: [] })
}));

const { addProfile, changeProfileName } = await import('./profiles.svelte');
const { dismissUnconfirmed, unconfirmed } = await import('./unconfirmed.svelte');

describe('profile changes', () => {
  for (const [name, change] of [
    ['add', () => addProfile('Office')],
    ['rename', () => changeProfileName(profile.id, 'Office')]
  ] as const) {
    it(`${name}: a committed change returns the profile`, async () => {
      dismissUnconfirmed();
      expect(await change()).toEqual(profile);
      expect(unconfirmed.shown).toBe(false);
    });

    it(`${name}: an unconfirmed change is sent once, refreshed and warned`, async () => {
      dismissUnconfirmed();
      const before = { ...calls };
      refusals.push(new ApiError('STATE_UNSYNCED', 'saved, not confirmed', 500));
      expect(await change()).toBeUndefined();
      expect([
        calls.mutations - before.mutations,
        calls.reads > before.reads,
        unconfirmed.shown
      ]).toEqual([1, true, true]);
    });

    it(`${name}: a refusal still throws`, async () => {
      dismissUnconfirmed();
      refusals.push(new ApiError('CONFLICT', 'name in use', 409));
      await expect(change()).rejects.toMatchObject({ code: 'CONFLICT' });
      expect(unconfirmed.shown).toBe(false);
    });
  }
});
