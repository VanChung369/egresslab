import {
  ipEventKinds,
  type IPHistoryEntry,
  type IPStatus,
  type IPStatusView
} from '$lib/types/ip-status';
import { routeStates } from '$lib/types/routes';
import { array, boolean, object, oneOf, optional, string, timestamp } from '../decode';

const decodeHistoryEntry = object<IPHistoryEntry>({
  at: timestamp,
  kind: oneOf(ipEventKinds),
  profile_id: optional(string),
  runtime_id: optional(string),
  reservation_id: optional(string),
  endpoint_id: optional(string),
  egress_ipv4: optional(string),
  error_code: optional(string)
});

const decodeIPStatus = object<IPStatus>({
  reservation_id: string,
  profile_id: string,
  runtime_id: string,
  namespace: string,
  generation: string,
  egress_ipv4: string,
  reserved_at: timestamp,
  probed_at: timestamp,
  route_state: oneOf(routeStates),
  lease_prepared: boolean,
  monitor_healthy: boolean,
  endpoint_ids: array(string),
  last_check: optional(decodeHistoryEntry)
});

export const decodeIPStatusView = object<IPStatusView>({
  observed_at: optional(timestamp),
  error_code: optional(string),
  items: array(decodeIPStatus),
  history: array(decodeHistoryEntry)
});
