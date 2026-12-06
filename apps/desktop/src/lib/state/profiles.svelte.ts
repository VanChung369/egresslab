import { apiConfig } from '$lib/api/config';
import { toApiError, type ApiError } from '$lib/api/errors';
import { createProfile, getProfiles, updateProfile } from '$lib/api/services/profiles';
import { getRoutes } from '$lib/api/services/routes';
import { createRefreshGate } from '$lib/refresh';
import { topologyOf, type RouteDefinition, type RoutingProfile } from '$lib/types/profile';
import {
  routeState,
  type LeaseStatus,
  type ManagedTunnel,
  type ReservedIP,
  type RouteState,
  type RouteView
} from '$lib/types/routes';
import { currentTime } from './clock.svelte';
import { settle } from './unconfirmed.svelte';

type ProfilesState = {
  profiles: RoutingProfile[];
  routes: RouteView | null;
  profilesError: ApiError | null;
  routesError: ApiError | null;
  loaded: boolean;
};

export type ProfileRoute = {
  tunnel?: ManagedTunnel;
  reservation?: ReservedIP;
  lease?: LeaseStatus;
};

// read: one fresh view without an error. Anything else shows every route as unknown.
export const routesConditions = {
  loading: 'loading',
  failed: 'failed',
  unread: 'unread',
  stale: 'stale',
  read: 'read'
} as const;

export type RoutesCondition = (typeof routesConditions)[keyof typeof routesConditions];

const state = $state<ProfilesState>({
  profiles: [],
  routes: null,
  profilesError: null,
  routesError: null,
  loaded: false
});

const refreshes = createRefreshGate();

export function profilesState(): Readonly<ProfilesState> {
  return state;
}

const readProfiles = () => Promise.allSettled([getProfiles(), getRoutes()]);

// read is the shell snapshot's in its periodic poll.
export async function refreshProfiles(quiet = false, read = readProfiles): Promise<void> {
  const ticket = refreshes.start(quiet);
  if (ticket === undefined) return;

  try {
    const [profiles, routes] = await read();
    if (!refreshes.isLatest(ticket)) return;

    if (profiles.status === 'fulfilled') {
      state.profiles = profiles.value;
      state.profilesError = null;
    } else {
      state.profilesError = toApiError(profiles.reason);
    }

    if (routes.status === 'fulfilled') {
      state.routes = routes.value;
      state.routesError = null;
    } else {
      state.routes = null;
      state.routesError = toApiError(routes.reason);
    }
  } finally {
    if (refreshes.isLatest(ticket)) state.loaded = true;
    refreshes.finish();
  }
}

export function routesCondition(): RoutesCondition {
  if (state.routesError) return routesConditions.failed;
  const routes = state.routes;
  if (!routes) return routesConditions.loading;
  if (!routes.observed_at || routes.error_code) return routesConditions.unread;
  const age = currentTime() - Date.parse(routes.observed_at);
  return age > apiConfig.routeStaleMs ? routesConditions.stale : routesConditions.read;
}

export function readRoutes(): RouteView | null {
  return routesCondition() === routesConditions.read ? state.routes : null;
}

// The profiles and the routes are read apart: ready holds only for the topology of the profile shown.
export function routeStateOf(profileId: string): RouteState {
  const routes = readRoutes();
  if (!routes) return routeState.unknown;
  const tunnel = routes.tunnels.find((r) => r.profile_id === profileId);
  if (!tunnel) return routeState.disconnected;
  if (tunnel.state !== routeState.ready) return tunnel.state;
  const profile = state.profiles.find((p) => p.id === profileId);
  if (!profile) return state.profilesError ? routeState.unknown : routeState.attention;
  return tunnel.verified_topology === topologyOf(profile.route)
    ? routeState.ready
    : routeState.attention;
}

export function profileRoute(profileId: string): ProfileRoute {
  const routes = readRoutes();
  return {
    tunnel: routes?.tunnels.find((r) => r.profile_id === profileId),
    reservation: routes?.reservations.find((r) => r.profile_id === profileId),
    lease: routes?.leases.find((r) => r.profile_id === profileId)
  };
}

export async function addProfile(
  name: string,
  route?: RouteDefinition,
  preferredRuntimeId?: string
): Promise<RoutingProfile | undefined> {
  return settle(
    () => createProfile({ name, route, preferred_runtime_id: preferredRuntimeId }),
    refreshProfiles
  );
}

export async function changeProfile(
  id: string,
  name: string,
  route?: RouteDefinition,
  preferredRuntimeId?: string
): Promise<RoutingProfile | undefined> {
  return settle(
    () => updateProfile(id, { name, route, preferred_runtime_id: preferredRuntimeId }),
    refreshProfiles
  );
}

export function profileName(id: string): string {
  return state.profiles.find((p) => p.id === id)?.name ?? id;
}
