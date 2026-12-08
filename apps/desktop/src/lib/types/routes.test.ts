import { describe, expect, it } from 'vitest';
import type { RoutingProfile } from './profile';
import { isMonitoredRoute, topologyChanged, type ManagedTunnel } from './routes';

describe('topologyChanged', () => {
  const built: ManagedTunnel = {
    profile_id: 'p1',
    lab_state: 'tunnel_configured',
    state: 'attention',
    observed_topology: 'single_hop'
  };

  const cases: [string, ManagedTunnel | undefined, string, boolean][] = [
    ['edited under its tunnel', built, 'double_hop', true],
    ['no tunnel', undefined, 'double_hop', false],
    ['the same topology', built, 'single_hop', false],
    ['no lab shown', { ...built, observed_topology: undefined }, 'double_hop', false],
    ['a lab not configured', { ...built, lab_state: 'sealed' }, 'double_hop', false]
  ];

  for (const [name, tunnel, asked, changed] of cases) {
    it(name, () => {
      expect(topologyChanged(tunnel, asked)).toBe(changed);
    });
  }
});

describe('isMonitoredRoute', () => {
  const profile: RoutingProfile = {
    id: 'p1',
    name: 'Two hops',
    status: 'unconfigured',
    unique_ip_required: true,
    kill_switch_required: true,
    created_at: '2026-12-08T00:00:00Z',
    route: { topology: 'double_hop', transport: 'direct' }
  };
  const tunnel: ManagedTunnel = {
    profile_id: profile.id,
    state: 'attention',
    observed_topology: 'double_hop',
    lab_state: 'tunnel_configured',
    monitor_only: true
  };

  it('shows a healthy Double-hop observation as monitored', () => {
    expect(isMonitoredRoute(tunnel, profile)).toBe(true);
  });

  it('shows a provisioned Double-hop route as ready instead of monitored', () => {
    const ready: ManagedTunnel = {
      ...tunnel,
      state: 'ready',
      monitor_only: undefined,
      verified_topology: 'double_hop'
    };
    expect(isMonitoredRoute(ready, profile)).toBe(false);
    expect(topologyChanged(ready, 'double_hop')).toBe(false);
  });

  it('requires the monitor flag, configured lab, observed topology and current profile', () => {
    expect(isMonitoredRoute({ ...tunnel, monitor_only: undefined }, profile)).toBe(false);
    expect(isMonitoredRoute({ ...tunnel, lab_state: 'faulted' }, profile)).toBe(false);
    expect(isMonitoredRoute({ ...tunnel, observed_topology: 'single_hop' }, profile)).toBe(false);
    expect(isMonitoredRoute({ ...tunnel, state: 'ready' }, profile)).toBe(false);
    expect(isMonitoredRoute(tunnel, { ...profile, route: undefined })).toBe(false);
    expect(isMonitoredRoute(tunnel, undefined)).toBe(false);
  });
});
