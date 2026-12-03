export const routeStates = ['ready', 'disconnected', 'attention', 'unknown'] as const;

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
