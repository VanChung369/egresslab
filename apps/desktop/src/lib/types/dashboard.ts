import type { ControllerEvent } from './events';
import type { Totals } from './telemetry';

export type ResourceCount = {
  total: number;
  healthy: number;
  problem: number;
};

export const incidentLevel = {
  warning: 'warning',
  error: 'error'
} as const;

export const incidentLevels = Object.values(incidentLevel);

export type IncidentLevel = (typeof incidentLevels)[number];

// An incident's code is its resource's kind and state, such as "endpoint.faulted".
export const incidentKind = { route: 'route', endpoint: 'endpoint' } as const;

export const incidentCode = (kind: string, state: string) => `${kind}.${state}`;

export const incidentKindOf = (code: string) => code.split('.', 1)[0];

export type Incident = {
  level: IncidentLevel;
  code: string;
  profile_id?: string;
  runtime_id?: string;
  endpoint_id?: string;
  error_code?: string;
};

// The routes read at observed_at, the runtimes at runtimes_observed_at, the counters at sampled_at.
export type DashboardView = {
  observed_at?: string;
  runtimes_observed_at?: string;
  sampled_at?: string;
  error_code?: string;
  runtimes: ResourceCount;
  profiles: ResourceCount;
  tunnels: ResourceCount;
  endpoints: ResourceCount;
  exit_ips: ResourceCount;
  traffic: Totals;
  incidents: Incident[];
  recent: ControllerEvent[];
};
