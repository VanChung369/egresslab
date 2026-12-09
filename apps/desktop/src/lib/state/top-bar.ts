import { apiConfig } from '$lib/api/config';
import type { Tone } from '$lib/components/tone';
import type { MessageKey } from '$lib/i18n/index.svelte';
import {
  incidentCode,
  incidentKind,
  incidentKindOf,
  incidentLevel,
  type DashboardView,
  type Incident
} from '$lib/types/dashboard';
import { endpointState } from '$lib/types/proxy-endpoints';
import { refreshEvents } from './events.svelte';
import { routesReadFresh } from './freshness';
import { dashboard } from './observability.svelte';
import { startPolling } from './polling';

const degradedEndpoint = incidentCode(incidentKind.endpoint, endpointState.degraded);

const routeJudged = (incident: Incident) =>
  incidentKindOf(incident.code) === incidentKind.route ||
  (incident.code === degradedEndpoint && !incident.error_code);

// Route health is claimed either way only on a fresh routes read.
export const routeHealthKnown = (view: DashboardView | null | undefined): boolean =>
  routesReadFresh(view);

// Incidents the routes judge are shown only while the routes read is fresh.
export function shownIncidents(view: DashboardView | null | undefined): Incident[] {
  if (!view) return [];
  const fresh = routesReadFresh(view);
  return view.incidents.filter((incident) => fresh || !routeJudged(incident));
}

export type TopBarHealth = { tone: Tone; key: MessageKey; count?: number };

export function topBarHealth(input: {
  controllerUnavailable: boolean;
  runtimesRead: boolean;
  trustedRuntimes: number;
  view: DashboardView | null;
}): TopBarHealth {
  if (input.controllerUnavailable) return { tone: 'critical', key: 'app.controllerUnavailable' };
  if (!input.runtimesRead) return { tone: 'neutral', key: 'app.healthUnknown' };
  if (input.trustedRuntimes === 0) return { tone: 'warning', key: 'app.setupRequired' };
  if (!input.view) return { tone: 'neutral', key: 'app.healthUnknown' };

  const incidents = shownIncidents(input.view);
  const count = incidents.length;
  if (incidents.some((incident) => incident.level === incidentLevel.error))
    return { tone: 'critical', key: 'app.degradedIncidents', count };
  if (count > 0) return { tone: 'warning', key: 'app.warningCount', count };
  if (!routeHealthKnown(input.view)) return { tone: 'neutral', key: 'app.healthUnknown' };
  return { tone: 'success', key: 'app.allRoutesVerified' };
}

// The top bar shows these on every screen, so the shell keeps them read.
export function startTopBarPolling(): () => void {
  const stops = [
    startPolling(dashboard.refresh, apiConfig.snapshotPollMs),
    startPolling(refreshEvents, apiConfig.eventsPollMs)
  ];
  return () => stops.forEach((stop) => stop());
}
