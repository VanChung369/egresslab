// The controller's rule for a profile's or an endpoint's name, after trimming.
export const nameLengthRange = { min: 2, max: 64 } as const;

export const routeTopologies = ['single_hop', 'double_hop'] as const;
export const routeTransports = ['direct'] as const;

// The controller sends its default, a single hop over direct WireGuard, as no route at all.
export type RouteDefinition = {
  topology: (typeof routeTopologies)[number];
  transport: (typeof routeTransports)[number];
  // The provider chains servers behind one config: only the exit is verified.
  provider_multi_hop?: boolean;
};

export type RoutingProfile = {
  id: string;
  name: string;
  status: string;
  unique_ip_required: boolean;
  kill_switch_required: boolean;
  tunnel_id?: string;
  route?: RouteDefinition;
  created_at: string;
};
