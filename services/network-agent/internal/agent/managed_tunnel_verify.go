package agent

import "context"

// verifyConfiguredLocked checks a single-hop tunnel, or the whole route of a route's tunnel.
// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) verifyConfiguredLocked(ctx context.Context, t *managedTunnel) error {
	if t.route != nil {
		return b.verifyRouteLocked(ctx, t.route)
	}

	return b.verifyTunnelLocked(ctx, t)
}

// verifyTunnelLocked reads one tunnel back: link, firewall, IPv6, VM-namespace policy, peer, network.
// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) verifyTunnelLocked(ctx context.Context, t *managedTunnel) error {
	if err := b.sealed.manager.requireSameLocked(ctx, t.namespace, false); err != nil {
		return err
	}

	if err := b.requireInPlaceLocked(ctx, t); err != nil {
		return err
	}

	if err := b.firewallCheckLocked(ctx, t); err != nil {
		return err
	}

	if err := b.sealed.verifyIPv6Locked(ctx, t.namespace, true); err != nil {
		return err
	}

	if err := b.underlayCheckLocked(ctx, t); err != nil {
		return err
	}

	if err := b.verifyPeerLocked(ctx, t); err != nil {
		return err
	}

	return b.verifyNetworkLocked(ctx, t)
}

// beforePeerLocked runs before the peer, and with it the first handshake: the firewall, IPv6, the
// VM-namespace policy, the interface key and an empty peer list; for an exit also the whole entry and
// the path to the exit server through it. The caller must hold manager.mu.
func (b *ManagedTunnelBackend) beforePeerLocked(ctx context.Context, t *managedTunnel) error {
	if err := b.firewallCheckLocked(ctx, t); err != nil {
		return err
	}

	if err := b.sealed.verifyIPv6Locked(ctx, t.namespace, true); err != nil {
		return err
	}

	if err := b.underlayCheckLocked(ctx, t); err != nil {
		return err
	}

	if t.isExit() {
		if err := b.verifyTunnelLocked(ctx, t.route.entry); err != nil {
			return err
		}

		if err := b.verifyExitPathLocked(ctx, t.route); err != nil {
			return err
		}
	}

	return b.verifyBeforePeerLocked(ctx, t)
}

// firewallCheckLocked: the sealed policy, plus exactly the hop permits for an entry once they exist.
// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) firewallCheckLocked(ctx context.Context, t *managedTunnel) error {
	if r := t.route; r != nil && r.entry == t && r.permits.valid() {
		_, err := b.sealed.firewall.requireHopPolicyLocked(ctx, t.namespace, r.permits)
		return err
	}

	return b.sealed.firewall.requireSealedPolicyLocked(ctx, t.namespace)
}

// underlayCheckLocked: the accept table and fwmark of a single-hop tunnel or an entry; the drop table
// and fwmark of an exit. The caller must hold manager.mu.
func (b *ManagedTunnelBackend) underlayCheckLocked(ctx context.Context, t *managedTunnel) error {
	if !t.isExit() {
		return b.vpn.verifyUnderlayLocked(ctx, t.namespace)
	}

	if err := b.vpn.verifyExitDropLocked(ctx, t.route.dropTable, t.mark); err != nil {
		return err
	}

	return b.vpn.requireTunnelMarkLocked(ctx, t.namespace, t.mark)
}
