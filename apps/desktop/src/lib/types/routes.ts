export const routeState = {
  ready: 'ready',
  disconnected: 'disconnected',
  attention: 'attention',
  unknown: 'unknown'
} as const;

export const routeStates = Object.values(routeState);

// The lab states the controller reports that the app reads.
export const labState = {
  tunnelConfigured: 'tunnel_configured'
} as const;

export type RouteState = (typeof routeStates)[number];

export type ManagedTunnel = {
  profile_id: string;
  runtime_id?: string;
  namespace?: string;
  lab_state?: string;
  generation?: string;
  state: RouteState;
  error_code?: string;
};

export type ReservedIP = {
  id: string;
  profile_id: string;
  runtime_id: string;
  namespace: string;
  generation: string;
  egress_ipv4: string;
  reserved_at: string;
};

export type LeaseStatus = {
  profile_id: string;
  reservation_id: string;
  prepared: boolean;
  monitor_healthy: boolean;
  error_code?: string;
};

export type RouteView = {
  observed_at?: string;
  tunnels: ManagedTunnel[];
  reservations: ReservedIP[];
  leases: LeaseStatus[];
  error_code?: string;
};
