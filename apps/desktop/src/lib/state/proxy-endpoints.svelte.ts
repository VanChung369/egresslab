import { apiConfig } from '$lib/api/config';
import { toApiError, type ApiError } from '$lib/api/errors';
import {
  createProxyEndpoint,
  deleteProxyEndpoint,
  getEndpointStatus
} from '$lib/api/services/proxy-endpoints';
import { createRefreshGate } from '$lib/refresh';
import {
  endpointState,
  type EndpointState,
  type EndpointStatus,
  type EndpointView,
  type NewProxyEndpoint
} from '$lib/types/proxy-endpoints';
import { currentTime } from './clock.svelte';

type EndpointsState = {
  view: EndpointView | null;
  error: ApiError | null;
  loaded: boolean;
};

const state = $state<EndpointsState>({ view: null, error: null, loaded: false });

const refreshes = createRefreshGate();

const served: readonly EndpointState[] = [
  endpointState.starting,
  endpointState.listening,
  endpointState.ready,
  endpointState.degraded,
  endpointState.recovering,
  endpointState.stopping
];

export function endpointsState(): Readonly<EndpointsState> {
  return state;
}

export async function refreshEndpoints(quiet = false): Promise<void> {
  const ticket = refreshes.start(quiet);
  if (ticket === undefined) return;

  try {
    const view = await getEndpointStatus();
    if (!refreshes.isLatest(ticket)) return;
    state.view = view;
    state.error = null;
  } catch (error) {
    if (!refreshes.isLatest(ticket)) return;
    state.view = null;
    state.error = toApiError(error);
  } finally {
    if (refreshes.isLatest(ticket)) state.loaded = true;
    refreshes.finish();
  }
}

// The routes a served endpoint is judged by must be read, fresh and without an error; otherwise its
// route health is not claimed either way.
function routesFresh(): boolean {
  const view = state.view;
  if (!view?.observed_at || view.error_code) return false;
  return currentTime() - Date.parse(view.observed_at) <= apiConfig.routeStaleMs;
}

// An endpoint with its own error code (deleted while served) is degraded whatever the routes say.
export function shownState(item: EndpointStatus): EndpointState {
  if (
    item.error_code ||
    (item.state !== endpointState.ready && item.state !== endpointState.degraded)
  )
    return item.state;
  return routesFresh() ? item.state : endpointState.listening;
}

export function isServed(item: EndpointStatus): boolean {
  return served.includes(item.state);
}

export function servedFor(profileId: string): EndpointStatus | undefined {
  return state.view?.items.find((item) => item.profile_id === profileId && isServed(item));
}

export function endpointsFor(profileId: string): EndpointStatus[] {
  return state.view?.items.filter((item) => item.profile_id === profileId) ?? [];
}

export function endpointName(id: string): string {
  return state.view?.items.find((item) => item.endpoint_id === id)?.name || id;
}

export async function addProxyEndpoint(input: NewProxyEndpoint): Promise<void> {
  await createProxyEndpoint(input);
  await refreshEndpoints();
}

export async function removeProxyEndpoint(id: string): Promise<void> {
  await deleteProxyEndpoint(id);
  await refreshEndpoints();
}
