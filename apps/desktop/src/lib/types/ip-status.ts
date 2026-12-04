import type { RouteState } from './routes';

export const ipEventKind = {
  reserved: 'reserved',
  released: 'released',
  checkMatched: 'check_matched',
  checkMismatch: 'check_mismatch',
  checkFailed: 'check_failed'
} as const;

export const ipEventKinds = Object.values(ipEventKind);

export type IPEventKind = (typeof ipEventKinds)[number];

export type IPHistoryEntry = {
  at: string;
  kind: IPEventKind;
  profile_id?: string;
  runtime_id?: string;
  reservation_id?: string;
  endpoint_id?: string;
  egress_ipv4?: string;
  error_code?: string;
};

export type IPStatus = {
  reservation_id: string;
  profile_id: string;
  runtime_id: string;
  namespace: string;
  generation: string;
  egress_ipv4: string;
  reserved_at: string;
  probed_at: string;
  route_state: RouteState;
  lease_prepared: boolean;
  monitor_healthy: boolean;
  endpoint_ids: string[];
  last_check?: IPHistoryEntry;
};

// The holds judged by the routes read at observed_at; history is newest first, kept in memory.
export type IPStatusView = {
  observed_at?: string;
  error_code?: string;
  items: IPStatus[];
  history: IPHistoryEntry[];
};
