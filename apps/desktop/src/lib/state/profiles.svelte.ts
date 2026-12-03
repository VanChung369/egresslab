import { toApiError, type ApiError } from '$lib/api/errors';
import { createProfile, getProfiles, renameProfile } from '$lib/api/services/profiles';
import { getLeaseStatus, getReservations } from '$lib/api/services/reservations';
import { getManagedTunnels } from '$lib/api/services/tunnels';
import { createRefreshGate } from '$lib/refresh';
import type { Listing } from '$lib/types/listing';
import type { RoutingProfile } from '$lib/types/profile';
import type { LeaseStatus, ReservedIP } from '$lib/types/reservations';
import type { ManagedTunnel } from '$lib/types/tunnels';

type ProfilesState = {
  profiles: RoutingProfile[];
  tunnels: Listing<ManagedTunnel> | null;
  reservations: Listing<ReservedIP> | null;
  leases: Listing<LeaseStatus> | null;
  profilesError: ApiError | null;
  routesError: ApiError | null;
  loaded: boolean;
};

export type ProfileRoute = {
  tunnel?: ManagedTunnel;
  reservation?: ReservedIP;
  lease?: LeaseStatus;
};

const state = $state<ProfilesState>({
  profiles: [],
  tunnels: null,
  reservations: null,
  leases: null,
  profilesError: null,
  routesError: null,
  loaded: false
});

const refreshes = createRefreshGate();

export function profilesState(): Readonly<ProfilesState> {
  return state;
}

export async function refreshProfiles(quiet = false): Promise<void> {
  const ticket = refreshes.start(quiet);
  if (ticket === undefined) return;

  try {
    const [profiles, tunnels, reservations, leases] = await Promise.allSettled([
      getProfiles(),
      getManagedTunnels(),
      getReservations(),
      getLeaseStatus()
    ]);
    if (!refreshes.isLatest(ticket)) return;

    if (profiles.status === 'fulfilled') {
      state.profiles = profiles.value;
      state.profilesError = null;
    } else {
      state.profilesError = toApiError(profiles.reason);
    }

    const failed = [tunnels, reservations, leases].find((r) => r.status === 'rejected');
    if (tunnels.status === 'fulfilled') state.tunnels = tunnels.value;
    if (reservations.status === 'fulfilled') state.reservations = reservations.value;
    if (leases.status === 'fulfilled') state.leases = leases.value;
    state.routesError = failed ? toApiError(failed.reason) : null;
  } finally {
    if (refreshes.isLatest(ticket)) state.loaded = true;
    refreshes.finish();
  }
}

export async function addProfile(name: string): Promise<RoutingProfile> {
  const profile = await createProfile(name);
  await refreshProfiles();
  return profile;
}

export async function changeProfileName(id: string, name: string): Promise<RoutingProfile> {
  const profile = await renameProfile(id, name);
  await refreshProfiles();
  return profile;
}

export function profileName(id: string): string {
  return state.profiles.find((p) => p.id === id)?.name ?? id;
}

export function profileRoute(id: string): ProfileRoute {
  return {
    tunnel: state.tunnels?.items.find((r) => r.profile_id === id),
    reservation: state.reservations?.items.find((r) => r.profile_id === id),
    lease: state.leases?.items.find((r) => r.profile_id === id)
  };
}
