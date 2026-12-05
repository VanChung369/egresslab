import { apiConfig } from '$lib/api/config';
import { currentTime } from './clock.svelte';

type RoutesRead = { observed_at?: string; error_code?: string };

const appStartedAt = Date.now();

// A view judged by the routes is trusted only when they were read, without an error, within
// routeStaleMs; otherwise no route health is claimed either way.
export function routesReadFresh(view: RoutesRead | null | undefined): boolean {
  if (!view?.observed_at || view.error_code) return false;
  return currentTime() - Date.parse(view.observed_at) <= apiConfig.routeStaleMs;
}

// Never read and no error, while the app starts: the controller is still reading the helpers, which
// is loading, not a failure. Past the startup window it reads as unread.
export function routesPending(
  view: RoutesRead | null | undefined,
  startedAt: number = appStartedAt
): boolean {
  if (!view || view.observed_at || view.error_code) return false;
  return currentTime() - startedAt < apiConfig.startupRefreshMs;
}
