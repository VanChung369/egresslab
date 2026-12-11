import { describe, expect, it } from 'vitest';
import {
  nameFits,
  nameLengthRange,
  nameTooLong,
  routeKind,
  routeSupported,
  routeTransports,
  supportsAutomaticRecovery,
  supportsMonitoredConnect,
  supportsRouteConnect,
  transportChoices,
  transportOf,
  trimName,
  type RouteDefinition
} from './profile';

describe('names as the controller measures them', () => {
  const emoji = '\u{1F600}';
  const cases: [string, string, boolean][] = [
    ['one emoji is one character', emoji, false],
    ['two emoji', emoji.repeat(2), true],
    ['the longest name in emoji', emoji.repeat(nameLengthRange.max), true],
    ['one character too many', emoji.repeat(nameLengthRange.max + 1), false],
    ['surrounding spaces are not counted', '  a  ', false],
    ['a next-line character is trimmed', '\u0085a\u0085', false],
    ['a byte-order mark is trimmed too', '\ufeffa', false],
    ['ideographic spaces are trimmed', '\u3000ab\u3000', true]
  ];

  it.each(cases)('%s', (_, name, fits) => {
    expect(nameFits(name)).toBe(fits);
  });

  // Go's strings.TrimSpace, as the controller trims before it counts.
  const goSpace =
    /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+|[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+$/g;
  const goTrim = (name: string) => name.replace(goSpace, '');

  it.each([
    '\u0085a\u00a0b\u2029',
    '\ufeff ab \ufeff',
    '\u3000\u{1F600}\u{1F600}\u200b',
    ' x\u180ey '
  ])('the controller counts the sent name %j as it is counted here', (name) => {
    const sent = trimName(name);
    expect(goTrim(sent)).toBe(sent);
    expect(nameFits(name)).toBe(
      [...goTrim(sent)].length >= nameLengthRange.min &&
        [...goTrim(sent)].length <= nameLengthRange.max
    );
  });

  it('too long is told apart, measured as the controller measures', () => {
    const emoji = '\u{1F600}';
    expect(nameTooLong(emoji.repeat(nameLengthRange.max))).toBe(false);
    expect(nameTooLong(`  ${'a'.repeat(nameLengthRange.max)}  `)).toBe(false);
    expect(nameTooLong(emoji.repeat(nameLengthRange.max + 1))).toBe(true);
    expect(nameTooLong('a')).toBe(false);
  });

  it('trims what the controller trims', () => {
    expect(trimName('\u00a0\tab c\u2029')).toBe('ab c');
    expect(trimName('\ufeff\u0085ab')).toBe('ab');
  });
});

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
    ['double hop', { topology: 'double_hop', transport: 'direct' }, 'double_hop', true]
  ];

  for (const [name, route, kind, supported] of cases) {
    it(name, () => {
      expect([routeKind(route), routeSupported(route)]).toEqual([kind, supported]);
    });
  }
});

it('supports direct Double-hop Connect, endpoint serving and automatic recovery', () => {
  const direct = { topology: 'double_hop', transport: 'direct' } as const;
  expect(supportsMonitoredConnect(direct)).toBe(true);
  expect(supportsRouteConnect(direct)).toBe(true);
  expect(routeSupported(direct)).toBe(true);
  expect(supportsAutomaticRecovery(direct)).toBe(true);
  expect(supportsAutomaticRecovery({ ...direct, provider_multi_hop: true })).toBe(false);
  expect(supportsAutomaticRecovery()).toBe(true);
  expect(
    supportsAutomaticRecovery({
      topology: 'single_hop',
      transport: 'direct',
      provider_multi_hop: true
    })
  ).toBe(true);
  expect(supportsRouteConnect({ ...direct, provider_multi_hop: true })).toBe(false);
  expect(supportsRouteConnect()).toBe(true);
});

describe('transport choices', () => {
  it('offers only direct as available', () => {
    expect(
      transportChoices.filter((choice) => choice.available).map((choice) => choice.id)
    ).toEqual(['direct']);
  });

  it('shows wstunnel as unavailable', () => {
    expect(transportChoices.find((choice) => choice.id === 'wstunnel')).toEqual({
      id: 'wstunnel',
      available: false
    });
  });

  it('keeps the wire schema direct-only', () => {
    expect(routeTransports).toEqual(['direct']);
  });

  it('reads an omitted route as direct', () => {
    expect(transportOf()).toBe('direct');
    expect(transportOf({ topology: 'double_hop', transport: 'direct' })).toBe('direct');
  });
});

describe('routes the engine cannot build', () => {
  const unsupported: [string, unknown][] = [
    ['single hop over wstunnel', { topology: 'single_hop', transport: 'wstunnel' }],
    ['double hop over wstunnel', { topology: 'double_hop', transport: 'wstunnel' }],
    [
      "the provider's chain over wstunnel",
      { topology: 'single_hop', transport: 'wstunnel', provider_multi_hop: true }
    ],
    ['no transport', { topology: 'single_hop' }],
    ['an unknown topology', { topology: 'triple_hop', transport: 'direct' }]
  ];

  it.each(unsupported)('refuses %s', (_, value) => {
    const route = value as RouteDefinition;
    expect(routeSupported(route)).toBe(false);
    expect(supportsRouteConnect(route)).toBe(false);
    expect(supportsAutomaticRecovery(route)).toBe(false);
    expect(supportsMonitoredConnect(route)).toBe(false);
  });
});
