import { describe, expect, it } from 'vitest';
import {
  routeKind,
  routeSupported,
  supportsMonitoredConnect,
  supportsRouteConnect,
  type RouteDefinition
} from './profile';

describe('routeKind', () => {
  const cases: [string, RouteDefinition | undefined, string, boolean][] = [
    ['omitted', undefined, 'single_hop', true],
    ['single hop', { topology: 'single_hop', transport: 'direct' }, 'single_hop', true],
    [
      "the provider's chain",
      { topology: 'single_hop', transport: 'direct', provider_multi_hop: true },
      'provider_multi_hop',
      true
    ],
    ['double hop', { topology: 'double_hop', transport: 'direct' }, 'double_hop', false]
  ];

  for (const [name, route, kind, supported] of cases) {
    it(name, () => {
      expect([routeKind(route), routeSupported(route)]).toEqual([kind, supported]);
    });
  }
});

it('offers Double-hop Connect with application serving disabled', () => {
  const direct = { topology: 'double_hop', transport: 'direct' } as const;
  expect(supportsMonitoredConnect(direct)).toBe(true);
  expect(supportsRouteConnect(direct)).toBe(true);
  expect(routeSupported(direct)).toBe(false);
  expect(supportsRouteConnect({ ...direct, provider_multi_hop: true })).toBe(false);
  expect(supportsRouteConnect()).toBe(true);
});
