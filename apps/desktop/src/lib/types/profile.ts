// The controller's rule for a profile's or an endpoint's name, after trimming.
export const nameLengthRange = { min: 2, max: 64 } as const;

export const routeTopologies = ['single_hop', 'double_hop'] as const;
export const routeTransports = ['direct'] as const;
export const routeStageRoles = ['entry', 'exit'] as const;
export type RouteStageRole = (typeof routeStageRoles)[number];

// The controller sends its default, a single hop over direct WireGuard, as no route at all.
export type RouteDefinition = {
  topology: (typeof routeTopologies)[number];
  transport: (typeof routeTransports)[number];
  // The provider chains servers behind one config: only the exit is verified.
  provider_multi_hop?: boolean;
};

export type RouteKind = 'single_hop' | 'provider_multi_hop' | 'double_hop';

export function routeKind(route?: RouteDefinition): RouteKind {
  if (route?.topology === 'double_hop') return 'double_hop';
  return route?.provider_multi_hop ? 'provider_multi_hop' : 'single_hop';
}

// This describes supported topologies. A helper observation determines readiness.
export function routeSupported(route?: RouteDefinition): boolean {
  return routeKind(route) !== 'double_hop' || supportsMonitoredConnect(route);
}

export function supportsAutomaticRecovery(route?: RouteDefinition): boolean {
  return routeKind(route) !== 'double_hop';
}

export function supportsMonitoredConnect(route?: RouteDefinition): boolean {
  return (
    route?.topology === 'double_hop' && route.transport === 'direct' && !route.provider_multi_hop
  );
}

export function supportsRouteConnect(route?: RouteDefinition): boolean {
  return routeSupported(route);
}

export function topologyOf(route?: RouteDefinition): RouteDefinition['topology'] {
  return route?.topology ?? 'single_hop';
}

export type RoutingProfile = {
  id: string;
  name: string;
  status: string;
  unique_ip_required: boolean;
  kill_switch_required: boolean;
  tunnel_id?: string;
  route?: RouteDefinition;
  preferred_runtime_id?: string;
  created_at: string;
};
