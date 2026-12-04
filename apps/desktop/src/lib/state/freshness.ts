import { apiConfig } from '$lib/api/config';
import { currentTime } from './clock.svelte';

type RoutesRead = { observed_at?: string; error_code?: string };

// A view judged by the routes is trusted only when they were read, without an error, within
// routeStaleMs; otherwise no route health is claimed either way.
export function routesReadFresh(view: RoutesRead | null | undefined): boolean {
  if (!view?.observed_at || view.error_code) return false;
  return currentTime() - Date.parse(view.observed_at) <= apiConfig.routeStaleMs;
}
