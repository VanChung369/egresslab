import {
  incidentLevels,
  type DashboardView,
  type Incident,
  type ResourceCount
} from '$lib/types/dashboard';
import { array, integer, object, oneOf, optional, string, timestamp } from '../decode';
import { decodeEvent } from './events';
import { decodeTotals } from './telemetry';

const decodeCount = object<ResourceCount>({ total: integer, healthy: integer, problem: integer });

const decodeIncident = object<Incident>({
  level: oneOf(incidentLevels),
  code: string,
  profile_id: optional(string),
  runtime_id: optional(string),
  endpoint_id: optional(string),
  error_code: optional(string)
});

export const decodeDashboard = object<DashboardView>({
  observed_at: optional(timestamp),
  runtimes_observed_at: optional(timestamp),
  sampled_at: optional(timestamp),
  error_code: optional(string),
  runtimes: decodeCount,
  profiles: decodeCount,
  tunnels: decodeCount,
  endpoints: decodeCount,
  exit_ips: decodeCount,
  traffic: decodeTotals,
  incidents: array(decodeIncident),
  recent: array(decodeEvent)
});
