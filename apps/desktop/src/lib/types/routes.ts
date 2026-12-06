import type { RouteStageRole } from './profile';

export const routeState = {
  ready: 'ready',
  disconnected: 'disconnected',
  attention: 'attention',
  unknown: 'unknown'
} as const;

export const routeStates = Object.values(routeState);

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
  desired_topology?: string;
  observed_topology?: string;
  verified_topology?: string; // only while ready
};

// The profile shown asks for another topology than the tunnel the helper built: new streams are refused.
export function topologyChanged(tunnel: ManagedTunnel | undefined, asked: string): boolean {
  return (
    tunnel?.lab_state === labState.tunnelConfigured &&
    Boolean(tunnel.observed_topology) &&
    tunnel.observed_topology !== asked
  );
}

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
  tunnel_imports?: { profile_id: string; runtime_id: string; stage_role?: RouteStageRole }[];
  error_code?: string;
};
