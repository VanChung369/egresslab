import { describe, expect, it } from 'vitest';
import type { RoutingProfile } from '$lib/types/profile';
import type { ManagedTunnel, RouteView } from '$lib/types/routes';
import { refreshProfiles, routeStateOf } from './profiles.svelte';

const single = { id: 'profile_000000000000000a', name: 'One' } as RoutingProfile;
const double = {
  id: 'profile_000000000000000b',
  name: 'Two',
  route: { topology: 'double_hop', transport: 'direct' }
} as RoutingProfile;

const ready = (profileId: string): ManagedTunnel => ({
  profile_id: profileId,
  lab_state: 'tunnel_configured',
  state: 'ready',
  observed_topology: 'single_hop',
  verified_topology: 'single_hop'
});

async function load(profiles: RoutingProfile[] | Error, tunnels: ManagedTunnel[]) {
  const routes: RouteView = {
    observed_at: new Date().toISOString(),
    tunnels,
    reservations: [],
    leases: []
  };
  await refreshProfiles(false, async () => [
    profiles instanceof Error
      ? { status: 'rejected', reason: profiles }
      : { status: 'fulfilled', value: profiles },
    { status: 'fulfilled', value: routes }
  ]);
}

// /profiles and /routes are read apart, so a ready route is checked against the profile shown.
describe('routeStateOf', () => {
  it('ready for the topology of the profile shown', async () => {
    await load([single], [ready(single.id)]);
    expect(routeStateOf(single.id)).toBe('ready');
  });

  it('attention once the profile asks for another topology', async () => {
    await load([double], [ready(double.id)]);
    expect(routeStateOf(double.id)).toBe('attention');
  });

  it('attention for a profile not shown', async () => {
    await load([], [ready(single.id)]);
    expect(routeStateOf(single.id)).toBe('attention');
  });

  it('unknown for a profile not read', async () => {
    await load([], [ready(single.id)]);
    await load(new Error('unreadable'), [ready(single.id)]);
    expect(routeStateOf(single.id)).toBe('unknown');
  });

  it('attention for a ready route without a verified topology', async () => {
    await load([single], [{ ...ready(single.id), verified_topology: undefined }]);
    expect(routeStateOf(single.id)).toBe('attention');
  });

  it('other states as read, disconnected without a tunnel', async () => {
    await load([double], [{ ...ready(double.id), state: 'unknown' }]);
    expect(routeStateOf(double.id)).toBe('unknown');
    expect(routeStateOf(single.id)).toBe('disconnected');
  });
});
