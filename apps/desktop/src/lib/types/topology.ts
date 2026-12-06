import type { RouteStageRole } from './profile';

export const nodeKind = {
  endpoint: 'endpoint',
  profile: 'profile',
  runtime: 'runtime',
  entryHop: 'entry_hop',
  tunnel: 'tunnel',
  exitIp: 'exit_ip'
} as const;

export const nodeKinds = Object.values(nodeKind);

export type NodeKind = (typeof nodeKinds)[number];

export const health = {
  ok: 'ok',
  warn: 'warn',
  crit: 'crit',
  idle: 'idle'
} as const;

export const healths = Object.values(health);

export type Health = (typeof healths)[number];

export type TopologyNode = {
  id: string;
  kind: NodeKind;
  label: string;
  detail?: string;
  state: string;
  health: Health;
  profile_id?: string;
  runtime_id?: string;
  endpoint_id?: string;
  reservation_id?: string;
  // The route's or the endpoint's own error code, as the controller read it.
  error_code?: string;
  hop_role?: RouteStageRole;
};

export type TopologyEdge = {
  from: string;
  to: string;
  health: Health;
};

export type TopologyView = {
  observed_at?: string;
  error_code?: string;
  nodes: TopologyNode[];
  edges: TopologyEdge[];
};
