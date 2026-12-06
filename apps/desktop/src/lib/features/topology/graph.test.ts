import { describe, expect, it } from 'vitest';
import type { TopologyEdge, TopologyNode, TopologyView } from '$lib/types/topology';
import { buildGraph, issueNodes, layout, pathOf, pathSummary, stateText, subgraph } from './graph';

const node = (
  id: string,
  state: string,
  health: TopologyNode['health'],
  profile?: string
): TopologyNode => ({
  id,
  kind: id.split(':')[0] as TopologyNode['kind'],
  label: id,
  state,
  health,
  profile_id: profile,
  endpoint_id: id.startsWith('endpoint:') ? id.slice('endpoint:'.length) : undefined
});

const edge = (from: string, to: string, health: TopologyEdge['health']): TopologyEdge => ({
  from,
  to,
  health
});

it('places an observed entry hop before the exit tunnel', () => {
  const graph = buildGraph(
    {
      nodes: [
        node('profile:p', 'attention', 'warn', 'p'),
        {
          ...node('hop:p:entry', 'tunnel_configured', 'warn', 'p'),
          kind: 'entry_hop',
          hop_role: 'entry'
        },
        {
          ...node('hop:p:exit', 'tunnel_configured', 'warn', 'p'),
          kind: 'tunnel',
          hop_role: 'exit'
        }
      ],
      edges: [edge('profile:p', 'hop:p:entry', 'warn'), edge('hop:p:entry', 'hop:p:exit', 'warn')]
    },
    true
  );
  expect(
    layout(graph)
      .filter((node) => node.hop_role)
      .map((node) => node.column)
  ).toEqual([3, 4]);
  expect([...pathOf(graph, 'profile:p')]).toEqual(['profile:p', 'hop:p:entry', 'hop:p:exit']);
});

// Two profiles on one runtime: p1 serves e1 (ready) and e2 (degraded, deleted while served), p2
// serves e3 (faulted) and its route needs attention, its lease unread.
const view: TopologyView = {
  nodes: [
    node('endpoint:e1', 'ready', 'ok', 'p1'),
    { ...node('endpoint:e2', 'degraded', 'warn', 'p1'), error_code: 'ENDPOINT_NOT_FOUND' },
    node('endpoint:e3', 'faulted', 'crit', 'p2'),
    node('profile:p1', 'ready', 'ok', 'p1'),
    { ...node('profile:p2', 'attention', 'warn', 'p2'), error_code: 'LAB_BUSY' },
    node('runtime:rt', 'online', 'ok'),
    node('tunnel:t1', 'tunnel_configured', 'ok', 'p1'),
    node('tunnel:t2', 'tunnel_configured', 'warn', 'p2'),
    node('exit_ip:x1', 'ready', 'ok', 'p1'),
    node('exit_ip:x2', 'attention', 'warn', 'p2')
  ],
  edges: [
    edge('endpoint:e1', 'profile:p1', 'ok'),
    edge('endpoint:e2', 'profile:p1', 'warn'),
    edge('endpoint:e3', 'profile:p2', 'crit'),
    edge('profile:p1', 'runtime:rt', 'ok'),
    edge('profile:p2', 'runtime:rt', 'warn'),
    edge('runtime:rt', 'tunnel:t1', 'ok'),
    edge('runtime:rt', 'tunnel:t2', 'warn'),
    edge('tunnel:t1', 'exit_ip:x1', 'ok'),
    edge('tunnel:t2', 'exit_ip:x2', 'warn'),
    edge('endpoint:e1', 'profile:gone', 'ok')
  ]
};

const noErrors: TopologyView = {
  ...view,
  nodes: view.nodes.map((n) => ({ ...n, error_code: undefined }))
};

const states = (graph: { nodes: readonly { id: string; state: string; health: string }[] }) =>
  Object.fromEntries(graph.nodes.map((n) => [n.id, `${n.state}/${n.health}`]));
const errorCodes = (graph: ReturnType<typeof buildGraph>) =>
  Object.fromEntries(graph.nodes.filter((n) => n.error_code).map((n) => [n.id, n.error_code]));
const edgeHealths = (graph: ReturnType<typeof buildGraph>) =>
  graph.edges.map((e) => `${e.from}>${e.to}:${e.health}`);

describe('buildGraph', () => {
  const asRead = states(view);

  // [case, routes fresh, the view, nodes that change, edges after the drop]
  const cases: [string, boolean, TopologyView, Record<string, string>, string[]][] = [
    [
      'fresh routes: every node and edge as read',
      true,
      view,
      {},
      [
        'endpoint:e1>profile:p1:ok',
        'endpoint:e2>profile:p1:warn',
        'endpoint:e3>profile:p2:crit',
        'profile:p1>runtime:rt:ok',
        'profile:p2>runtime:rt:warn',
        'runtime:rt>tunnel:t1:ok',
        'runtime:rt>tunnel:t2:warn',
        'tunnel:t1>exit_ip:x1:ok',
        'tunnel:t2>exit_ip:x2:warn'
      ]
    ],
    [
      'stale routes: only the runtime, a faulted endpoint and one with its own error keep theirs',
      false,
      view,
      {
        'endpoint:e1': 'listening/idle',
        'profile:p1': 'unknown/idle',
        'profile:p2': 'unknown/idle',
        'tunnel:t1': 'unknown/idle',
        'tunnel:t2': 'unknown/idle',
        'exit_ip:x1': 'unknown/idle',
        'exit_ip:x2': 'unknown/idle'
      },
      [
        'endpoint:e1>profile:p1:idle',
        'endpoint:e2>profile:p1:warn',
        'endpoint:e3>profile:p2:crit',
        'profile:p1>runtime:rt:idle',
        'profile:p2>runtime:rt:idle',
        'runtime:rt>tunnel:t1:idle',
        'runtime:rt>tunnel:t2:idle',
        'tunnel:t1>exit_ip:x1:idle',
        'tunnel:t2>exit_ip:x2:idle'
      ]
    ],
    [
      'stale routes and no endpoint errors read: a degraded endpoint shows listening',
      false,
      noErrors,
      {
        'endpoint:e1': 'listening/idle',
        'endpoint:e2': 'listening/idle',
        'profile:p1': 'unknown/idle',
        'profile:p2': 'unknown/idle',
        'tunnel:t1': 'unknown/idle',
        'tunnel:t2': 'unknown/idle',
        'exit_ip:x1': 'unknown/idle',
        'exit_ip:x2': 'unknown/idle'
      },
      [
        'endpoint:e1>profile:p1:idle',
        'endpoint:e2>profile:p1:idle',
        'endpoint:e3>profile:p2:crit',
        'profile:p1>runtime:rt:idle',
        'profile:p2>runtime:rt:idle',
        'runtime:rt>tunnel:t1:idle',
        'runtime:rt>tunnel:t2:idle',
        'tunnel:t1>exit_ip:x1:idle',
        'tunnel:t2>exit_ip:x2:idle'
      ]
    ]
  ];

  it.each(cases)('%s', (_, fresh, read, changes, edges) => {
    const graph = buildGraph(read, fresh);
    expect(states(graph)).toEqual({ ...asRead, ...changes });
    expect(edgeHealths(graph)).toEqual(edges);
    expect(graph.down.get('runtime:rt')).toEqual(['tunnel:t1', 'tunnel:t2']);
    expect(graph.up.get('profile:p1')).toEqual(['endpoint:e1', 'endpoint:e2']);
    expect(graph.down.has('profile:gone')).toBe(false);
  });

  it('keeps a route error code only with fresh routes, an endpoint one always', () => {
    expect(errorCodes(buildGraph(view, true))).toEqual({
      'endpoint:e2': 'ENDPOINT_NOT_FOUND',
      'profile:p2': 'LAB_BUSY'
    });
    expect(errorCodes(buildGraph(view, false))).toEqual({ 'endpoint:e2': 'ENDPOINT_NOT_FOUND' });
  });
});

describe('graph paths and layout', () => {
  const fresh = buildGraph(view, true);
  const stale = buildGraph(view, false);
  const sorted = (ids: Iterable<string>) => [...ids].sort();

  // A path keeps to the profile it starts in; only the shared runtime reaches every profile.
  const paths: [string, string[]][] = [
    ['endpoint:e1', ['endpoint:e1', 'exit_ip:x1', 'profile:p1', 'runtime:rt', 'tunnel:t1']],
    ['tunnel:t2', ['endpoint:e3', 'exit_ip:x2', 'profile:p2', 'runtime:rt', 'tunnel:t2']],
    ['runtime:rt', sorted(view.nodes.map((n) => n.id))],
    ['endpoint:none', []]
  ];

  it.each(paths)('pathOf(%s)', (id, expected) => {
    expect(sorted(pathOf(fresh, id))).toEqual(expected);
  });

  it('pathSummary counts one path per endpoint, by its worst part', () => {
    expect(pathSummary(fresh)).toEqual({ total: 3, ok: 1, warn: 1, crit: 1, idle: 0 });
    expect(pathSummary(stale)).toEqual({ total: 3, ok: 0, warn: 1, crit: 1, idle: 1 });
  });

  it('issueNodes holds every path through a node in trouble', () => {
    const all = sorted(view.nodes.map((n) => n.id).filter((id) => id !== 'endpoint:e1'));
    expect(sorted(issueNodes(fresh))).toEqual(all);
    expect(sorted(issueNodes(stale))).toEqual(all);
  });

  it('layout bands each profile by its endpoints and centres the runtime on them', () => {
    const rows = Object.fromEntries(layout(fresh).map((n) => [n.id, [n.column, n.row]]));
    expect(rows).toEqual({
      'endpoint:e1': [0, 0],
      'endpoint:e2': [0, 1],
      'endpoint:e3': [0, 2],
      'profile:p1': [1, 0.5],
      'profile:p2': [1, 2],
      'runtime:rt': [2, 1.25],
      'tunnel:t1': [3, 0.5],
      'tunnel:t2': [3, 2],
      'exit_ip:x1': [4, 0.5],
      'exit_ip:x2': [4, 2]
    });
  });

  it('subgraph keeps the nodes asked and the edges between them', () => {
    const part = subgraph(stale, pathOf(stale, 'endpoint:e2'));
    expect(sorted(part.nodes.map((n) => n.id))).toEqual(sorted(pathOf(stale, 'endpoint:e2')));
    expect(edgeHealths(part)).toEqual([
      'endpoint:e2>profile:p1:warn',
      'profile:p1>runtime:rt:idle',
      'runtime:rt>tunnel:t1:idle',
      'tunnel:t1>exit_ip:x1:idle'
    ]);
  });

  const texts: [string, TopologyNode, string][] = [
    ['a stale route', stale.byId.get('profile:p1') as TopologyNode, 'Unknown'],
    ['an endpoint', stale.byId.get('endpoint:e1') as TopologyNode, 'Listening'],
    ['a profile', fresh.byId.get('profile:p2') as TopologyNode, 'Needs attention'],
    ['a runtime', fresh.byId.get('runtime:rt') as TopologyNode, 'Online'],
    ['a tunnel', fresh.byId.get('tunnel:t1') as TopologyNode, 'Tunnel configured'],
    ['an unknown state', node('tunnel:t9', 'mystery', 'idle'), 'mystery']
  ];

  it.each(texts)('stateText of %s', (_, item, expected) => {
    expect(stateText(item)).toBe(expected);
  });
});
