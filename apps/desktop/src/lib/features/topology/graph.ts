import { worstHealth } from '$lib/features/observability';
import { hasMessage, t } from '$lib/i18n/index.svelte';
import { endpointState } from '$lib/types/proxy-endpoints';
import { routeState } from '$lib/types/routes';
import {
  health,
  nodeKind,
  nodeKinds,
  type Health,
  type NodeKind,
  type TopologyEdge,
  type TopologyNode,
  type TopologyView
} from '$lib/types/topology';

export type Graph = {
  nodes: TopologyNode[];
  edges: TopologyEdge[];
  byId: Map<string, TopologyNode>;
  down: Map<string, string[]>;
  up: Map<string, string[]>;
};

export function columnKinds(graph: Graph | null): NodeKind[] {
  const hasEntry = graph?.nodes.some((node) => node.kind === nodeKind.entryHop);
  return nodeKinds.filter((kind) => kind !== nodeKind.entryHop || hasEntry);
}

// With routes old or unread, only what does not come from them keeps its health: a runtime's (read
// from the runtimes) and an endpoint's own state that is not ready or degraded, or that carries its
// own error code (deleted while served). A route's error code goes with its state.
function trustNode(node: TopologyNode, fresh: boolean): TopologyNode {
  if (fresh || node.kind === nodeKind.runtime) return node;
  if (node.kind === nodeKind.endpoint) {
    const judged =
      (node.state === endpointState.ready || node.state === endpointState.degraded) &&
      !node.error_code;
    return judged ? { ...node, state: endpointState.listening, health: health.idle } : node;
  }
  const { error_code: _routeError, ...route } = node;
  return { ...route, state: routeState.unknown, health: health.idle };
}

export function buildGraph(view: TopologyView, fresh: boolean): Graph {
  const nodes = view.nodes.map((node) => trustNode(node, fresh));
  const byId = new Map(nodes.map((node) => [node.id, node]));
  const edges = view.edges
    .filter((edge) => byId.has(edge.from) && byId.has(edge.to))
    .map((edge) => {
      if (fresh) return edge;
      const from = byId.get(edge.from);
      return { ...edge, health: from?.kind === nodeKind.endpoint ? from.health : health.idle };
    });

  const down = new Map<string, string[]>();
  const up = new Map<string, string[]>();
  for (const edge of edges) {
    down.set(edge.from, [...(down.get(edge.from) ?? []), edge.to]);
    up.set(edge.to, [...(up.get(edge.to) ?? []), edge.from]);
  }
  return { nodes, edges, byId, down, up };
}

// The nodes upstream and downstream of one. Only a runtime is shared between profiles: a path that
// starts at a profile's node keeps to that profile's nodes past it.
export function pathOf(graph: Graph, id: string): Set<string> {
  const start = graph.byId.get(id);
  const seen = new Set<string>();
  if (!start) return seen;
  seen.add(id);
  const context = start.profile_id;

  const walk = (from: string, links: Map<string, string[]>) => {
    for (const next of links.get(from) ?? []) {
      const node = graph.byId.get(next);
      if (!node || seen.has(next)) continue;
      if (context && node.profile_id && node.profile_id !== context) continue;
      seen.add(next);
      walk(next, links);
    }
  };

  walk(id, graph.down);
  walk(id, graph.up);
  return seen;
}

export function pathHealth(graph: Graph, path: ReadonlySet<string>): Health {
  const nodes = [...path].map((id) => graph.byId.get(id)?.health ?? health.idle);
  const edges = graph.edges
    .filter((edge) => path.has(edge.from) && path.has(edge.to))
    .map((edge) => edge.health);
  return worstHealth([...nodes, ...edges]);
}

// A path is one proxy endpoint and everything it reaches.
export function pathSummary(graph: Graph): Record<Health, number> & { total: number } {
  const out = { total: 0, [health.ok]: 0, [health.warn]: 0, [health.crit]: 0, [health.idle]: 0 };
  for (const node of graph.nodes) {
    if (node.kind !== nodeKind.endpoint) continue;
    out.total += 1;
    out[pathHealth(graph, pathOf(graph, node.id))] += 1;
  }
  return out;
}

export function issueNodes(graph: Graph): Set<string> {
  const out = new Set<string>();
  for (const node of graph.nodes)
    if (node.health === health.warn || node.health === health.crit)
      for (const id of pathOf(graph, node.id)) out.add(id);
  return out;
}

export function stateText(node: TopologyNode): string {
  if (node.state === routeState.unknown) return t('topology.stateUnknown');
  const prefix = {
    [nodeKind.endpoint]: 'endpoints.state',
    [nodeKind.profile]: 'routes.state',
    [nodeKind.runtime]: 'runtimes.status',
    [nodeKind.entryHop]: 'topology.labState',
    [nodeKind.tunnel]: 'topology.labState',
    [nodeKind.exitIp]: 'routes.state'
  }[node.kind];
  const key = `${prefix}.${node.state}`;
  return hasMessage(key) ? t(key) : node.state;
}

export type Placed = TopologyNode & { column: number; row: number };

// Rows in node pitches. Each profile gets a band as tall as its endpoints, centred on it; its tunnel
// and exit IP sit level with it, and a runtime at the middle of its profiles.
export function layout(graph: Graph): Placed[] {
  const column = (kind: NodeKind) => graph.nodes.filter((node) => node.kind === kind);
  const profiles = column(nodeKind.profile);
  const endpointsOf = (profileId: string | undefined) =>
    column(nodeKind.endpoint).filter((node) => node.profile_id === profileId);

  const centre = new Map<string, number>();
  const wanted = new Map<string, number>();
  let top = 0;
  for (const profile of profiles) {
    const members = endpointsOf(profile.profile_id);
    const band = Math.max(1, members.length);
    const middle = top + (band - 1) / 2;
    centre.set(profile.profile_id ?? profile.id, middle);
    wanted.set(profile.id, middle);
    members.forEach((member, index) => wanted.set(member.id, top + index));
    top += band;
  }

  for (const node of graph.nodes) {
    if (wanted.has(node.id)) continue;
    if (node.kind === nodeKind.runtime) {
      const rows = (graph.up.get(node.id) ?? [])
        .map((id) => centre.get(graph.byId.get(id)?.profile_id ?? ''))
        .filter((row): row is number => row !== undefined);
      if (rows.length > 0) wanted.set(node.id, rows.reduce((a, b) => a + b, 0) / rows.length);
    } else if (node.profile_id !== undefined && centre.has(node.profile_id)) {
      wanted.set(node.id, centre.get(node.profile_id) ?? 0);
    }
  }

  const placed: Placed[] = [];
  for (const [columnIndex, kind] of columnKinds(graph).entries()) {
    const members = column(kind)
      .map((node, index) => ({ node, want: wanted.get(node.id) ?? Infinity, index }))
      .sort((a, b) => a.want - b.want || a.index - b.index);
    let next = 0;
    for (const { node, want } of members) {
      const row = Math.max(Number.isFinite(want) ? want : next, next);
      placed.push({ ...node, column: columnIndex, row });
      next = row + 1;
    }
  }
  return placed;
}

export function subgraph(graph: Graph, keep: ReadonlySet<string>): Graph {
  const nodes = graph.nodes.filter((node) => keep.has(node.id));
  const edges = graph.edges.filter((edge) => keep.has(edge.from) && keep.has(edge.to));
  return buildGraph({ nodes, edges }, true);
}
