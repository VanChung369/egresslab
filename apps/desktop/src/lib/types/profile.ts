// The controller's rule for a profile's or an endpoint's name, after trimming.
export const nameLengthRange = { min: 2, max: 64 } as const;

// JavaScript's white space and U+0085: all Go's strings.TrimSpace takes, so the controller counts
// what is sent as it is counted here.
const surroundingSpace = /^[\s\u0085]+|[\s\u0085]+$/g;

export const trimName = (name: string) => name.replace(surroundingSpace, '');

// Counted in code points, as the controller counts runes. An input's maxlength counts UTF-16 units
// instead, so the name inputs leave the limit to these.
const nameLength = (name: string) => [...trimName(name)].length;

export function nameFits(name: string): boolean {
  const length = nameLength(name);
  return length >= nameLengthRange.min && length <= nameLengthRange.max;
}

export const nameTooLong = (name: string) => nameLength(name) > nameLengthRange.max;

export const routeTopologies = ['single_hop', 'double_hop'] as const;
export const routeTransport = { direct: 'direct' } as const;
export const routeTransports = [routeTransport.direct] as const;
export type RouteTransport = (typeof routeTransports)[number];

export const transportChoices = [
  { id: routeTransport.direct, available: true },
  { id: 'wstunnel', available: false }
] as const;

export const routeStageRoles = ['entry', 'exit'] as const;
export type RouteStageRole = (typeof routeStageRoles)[number];

// The controller sends its default, a single hop over direct WireGuard, as no route at all.
export type RouteDefinition = {
  topology: (typeof routeTopologies)[number];
  transport: RouteTransport;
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
  if (route === undefined) return true;
  if (route.transport !== routeTransport.direct) return false;
  if (route.topology === 'single_hop') return true;
  return supportsMonitoredConnect(route);
}

export function supportsAutomaticRecovery(route?: RouteDefinition): boolean {
  return routeSupported(route);
}

export function supportsMonitoredConnect(route?: RouteDefinition): boolean {
  return (
    route?.topology === 'double_hop' &&
    route.transport === routeTransport.direct &&
    !route.provider_multi_hop
  );
}

export function supportsRouteConnect(route?: RouteDefinition): boolean {
  return routeSupported(route);
}

export function transportOf(route?: RouteDefinition): RouteTransport {
  return route?.transport ?? routeTransport.direct;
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
