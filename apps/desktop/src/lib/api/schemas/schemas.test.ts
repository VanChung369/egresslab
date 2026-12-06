import { describe, expect, it } from 'vitest';
import { eventLevels } from '$lib/types/events';
import { incidentLevels } from '$lib/types/dashboard';
import { ipEventKinds } from '$lib/types/ip-status';
import { operationKinds, operationStatuses } from '$lib/types/operations';
import { endpointStates, proxyProtocols } from '$lib/types/proxy-endpoints';
import { routeTopologies, routeTransports } from '$lib/types/profile';
import { runtimeProviders } from '$lib/types/runtime';
import { observedStatuses } from '$lib/types/runtime-status';
import { routeStates } from '$lib/types/routes';
import { metricsRanges } from '$lib/types/telemetry';
import { healths, nodeKinds } from '$lib/types/topology';
import { DecodeError, type Decoder } from '../decode';
import { decodeDashboard } from './dashboard';
import { decodeDiagnostics } from './diagnostics';
import { decodeEvents } from './events';
import { decodeHealth } from './health';
import { decodeIPStatusView } from './ip-status';
import { decodeOperation, decodeOperations } from './operations';
import { decodeRoutingProfile } from './profile';
import {
  decodeEndpointCredentials,
  decodeEndpointView,
  decodeProxyEndpoint
} from './proxy-endpoints';
import { decodeRecoveryPolicies, decodeRecoveryPolicy } from './recovery-policies';
import { replies } from './replies.fixture';
import { decodeRouteView } from './routes';
import { decodeRuntimeConfig } from './runtime-config';
import { decodeRuntimeStatus } from './runtime-status';
import { decodeRuntimeTargets } from './runtime-targets';
import { decodeMetrics, decodeMetricsHistory } from './telemetry';
import { decodeTopology } from './topology';

type Route = keyof typeof replies;

const decoders: Record<Route, Decoder<unknown>> = {
  health: decodeHealth,
  runtimeConfig: decodeRuntimeConfig,
  runtimeStatus: decodeRuntimeStatus,
  runtimeTargets: decodeRuntimeTargets,
  profile: decodeRoutingProfile,
  routes: decodeRouteView,
  proxyEndpoint: decodeProxyEndpoint,
  endpointStatus: decodeEndpointView,
  credentials: decodeEndpointCredentials,
  operation: decodeOperation,
  operations: decodeOperations,
  recoveryPolicy: decodeRecoveryPolicy,
  recoveryPolicies: decodeRecoveryPolicies,
  dashboard: decodeDashboard,
  topology: decodeTopology,
  metrics: decodeMetrics,
  history: decodeMetricsHistory,
  ipStatus: decodeIPStatusView,
  events: decodeEvents,
  diagnostics: decodeDiagnostics
};

const routes = Object.keys(decoders) as Route[];
const missing = Symbol('missing');
const any = (values: readonly string[]) => values.join(' | ');

// '$.items[0].rate' -> ['items', 0, 'rate']
const keysOf = (path: string) =>
  [...path.matchAll(/\.(\w+)|\[(\d+)\]/g)].map(([, key, index]) => key ?? Number(index));

// A copy of the route's valid reply with one field replaced, or removed for `missing`. JSON, not
// structuredClone: the fixture shares objects between fields, and a copy must not.
function changed(route: Route, path: string, value: unknown): unknown {
  const reply: Record<string | number, unknown> = JSON.parse(JSON.stringify(replies[route]));
  const keys = keysOf(path);
  const last = keys.pop() as string | number;
  const parent = keys.reduce((node, key) => node[key] as typeof node, reply);
  if (value === missing) delete parent[last];
  else parent[last] = value;
  return reply;
}

function refusal(decode: Decoder<unknown>, value: unknown) {
  try {
    decode(value, '$');
  } catch (error) {
    if (error instanceof DecodeError) return { path: error.path, expected: error.expected };
    throw error;
  }
  return 'accepted';
}

describe('route decoders', () => {
  it.each(routes)('%s: a valid reply decodes to itself', (route) => {
    expect(decoders[route](replies[route], '$')).toStrictEqual(replies[route]);
  });

  it.each(routes)('%s: a reply that is not an object is refused at $', (route) => {
    for (const value of [null, [], 'ok', undefined])
      expect(refusal(decoders[route], value)).toEqual({ path: '$', expected: 'object' });
  });

  const refused: [Route, string, unknown, string][] = [
    ['health', '$.version', missing, 'string'],
    ['health', '$.uptime_seconds', 1.5, 'integer'],
    ['health', '$.capabilities', [], 'object'],
    ['health', '$.capabilities.wsl', 'yes', 'boolean'],
    ['runtimeConfig', '$.runtimes[0].provider', 'docker', any(runtimeProviders)],
    ['runtimeConfig', '$.bindings[0].updated_at', null, 'timestamp'],
    ['runtimeStatus', '$.observed_at', null, 'timestamp'],
    ['runtimeStatus', '$.runtimes[0].status', 'asleep', any(observedStatuses)],
    ['runtimeTargets', '$.provider', 'docker', any(runtimeProviders)],
    ['runtimeTargets', '$.items', null, 'array'],
    ['runtimeTargets', '$.items[0].helper', missing, 'boolean'],
    ['profile', '$.created_at', 'yesterday', 'timestamp'],
    ['profile', '$.tunnel_id', null, 'string'],
    ['profile', '$.route', null, 'object'],
    ['profile', '$.route.topology', 'triple_hop', any(routeTopologies)],
    ['profile', '$.route.transport', 'obfuscated', any(routeTransports)],
    ['profile', '$.route.provider_multi_hop', 'yes', 'true'],
    ['profile', '$.route.provider_multi_hop', false, 'true'],
    ['profile', '$.route.hops', [], 'no such field'],
    ['routes', '$.tunnels[0].state', 'up', any(routeStates)],
    ['routes', '$.reservations', missing, 'array'],
    ['routes', '$.leases[0].prepared', 'true', 'boolean'],
    ['proxyEndpoint', '$.port', '1080', 'integer'],
    ['proxyEndpoint', '$.protocol', 'socks4', any(proxyProtocols)],
    ['endpointStatus', '$.items[0].state', 'paused', any(endpointStates)],
    ['endpointStatus', '$.items[0].metrics.bytes_sent', 2 ** 53, 'integer'],
    ['endpointStatus', '$.items[0].metrics', null, 'object'],
    ['credentials', '$.password', missing, 'string'],
    ['operation', '$.kind', 'reboot', any(operationKinds)],
    ['operation', '$.status', null, any(operationStatuses)],
    ['operations', '$.items[0].step', missing, 'string'],
    ['recoveryPolicy', '$.max_attempts', 2.5, 'integer'],
    ['recoveryPolicies', '$.items', {}, 'array'],
    ['dashboard', '$.exit_ips', missing, 'object'],
    ['dashboard', '$.traffic.download', Number.NaN, 'number'],
    ['dashboard', '$.incidents[0].level', 'info', any(incidentLevels)],
    ['dashboard', '$.recent[0].timestamp', '', 'timestamp'],
    ['topology', '$.nodes[0].kind', 'router', any(nodeKinds)],
    ['topology', '$.nodes[0].error_code', 7, 'string'],
    ['topology', '$.edges[0].health', 'bad', any(healths)],
    ['metrics', '$.items[0].rate', missing, 'object'],
    ['metrics', '$.items[0].rate.upload', Number.POSITIVE_INFINITY, 'number'],
    ['metrics', '$.totals.upload', '12', 'number'],
    ['history', '$.range', 'week', any(metricsRanges)],
    ['history', '$.series[0].samples[0].sampled_at', 1_733_392_800_000, 'timestamp'],
    ['history', '$.series[0].ended_at', null, 'timestamp'],
    ['ipStatus', '$.items[0].endpoint_ids[0]', 7, 'string'],
    ['ipStatus', '$.items[0].last_check', null, 'object'],
    ['ipStatus', '$.history[0].kind', 'moved', any(ipEventKinds)],
    ['events', '$.last_id', '7', 'integer'],
    ['events', '$.truncated', missing, 'boolean'],
    ['events', '$.items[0].level', 'debug', any(eventLevels)],
    ['events', '$.items[0].error_code', 7, 'string'],
    ['diagnostics', '$.controller.pid', '4242', 'integer'],
    ['diagnostics', '$.runtimes.runtimes[0].provider', 'docker', any(runtimeProviders)],
    ['diagnostics', '$.events.capacity', missing, 'integer']
  ];

  it.each(refused)('%s: %s = %o is refused at its path', (route, path, value, expected) => {
    expect(refusal(decoders[route], changed(route, path, value))).toEqual({ path, expected });
  });

  // What the decoders let through today: the shapes are frozen, so these are pinned, not endorsed.
  const accepted: [Route, string, unknown][] = [
    ['health', '$.extra', 'ignored'],
    ['endpointStatus', '$.items[0].extra', 'ignored'],
    ['metrics', '$.items[0].rate', null],
    ['history', '$.window_s', -1],
    ['endpointStatus', '$.items[0].metrics.bytes_sent', -1],
    ['dashboard', '$.observed_at', missing]
  ];

  it.each(accepted)('%s: %s = %o is accepted', (route, path, value) => {
    const reply = changed(route, path, value);
    const unknown = path.endsWith('.extra');
    const expected = unknown ? replies[route] : reply;
    expect(decoders[route](reply, '$')).toStrictEqual(expected);
  });
});

describe('profile routes', () => {
  const withRoute = (route: unknown) => {
    const profile: Record<string, unknown> = JSON.parse(JSON.stringify(replies.profile));
    if (route === missing) delete profile.route;
    else profile.route = route;
    return profile;
  };

  it('a profile without a route is the default single hop', () => {
    const profile = withRoute(missing);
    expect(decodeRoutingProfile(profile, '$')).toStrictEqual(profile);
  });

  it('a double hop decodes', () => {
    const profile = withRoute({ topology: 'double_hop', transport: 'direct' });
    expect(decodeRoutingProfile(profile, '$')).toStrictEqual(profile);
  });

  it.each([
    [{ topology: 'single_hop', transport: 'direct' }, '$.route', 'no route for the default'],
    [
      { topology: 'double_hop', transport: 'direct', provider_multi_hop: true },
      '$.route.provider_multi_hop',
      'single_hop only'
    ]
  ])('%o is refused', (route, path, expected) => {
    expect(refusal(decodeRoutingProfile, withRoute(route))).toEqual({ path, expected });
  });
});
