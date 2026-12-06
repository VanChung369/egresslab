import { describe, expect, it } from 'vitest';
import { topologyChanged, type ManagedTunnel } from './routes';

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
