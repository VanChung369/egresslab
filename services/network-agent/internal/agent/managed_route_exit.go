package agent

import (
	"context"
	"fmt"
	"net/netip"
)

// exitEndpoint: the exit server is a public IPv4 literal, so the VM's resolver never learns it, and its
// port is not 53 or 853, which the hop namespace's sealed DNS drops would block before the permits.
func exitEndpoint(cfg *ImportedWireGuardConfig) (netip.AddrPort, error) {
	ip, err := netip.ParseAddr(cfg.endpointHost)
	if port := cfg.endpointPort; err != nil || !allowedDNSAddress(ip) || port == 0 || port == 53 || port == 853 {
		return netip.AddrPort{}, fmt.Errorf("%w: the exit endpoint must be a public IPv4 address, its port not 53 or 853",
			ErrUnsupportedTunnelConfig)
	}

	return netip.AddrPortFrom(ip, cfg.endpointPort), nil
}

// hopTunnelMTU is wg-quick's derivation for a route's hop; an explicit MTU above it is refused, since a
// full-size packet would no longer fit once encrypted.
func hopTunnelMTU(underlay, explicit int) (int, error) {
	mtu, err := derivedTunnelMTU(underlay)
	if err != nil {
		return 0, err
	}

	if explicit > mtu {
		return 0, fmt.Errorf("%w: MTU %d is above the derived %d", ErrUnsupportedTunnelConfig, explicit, mtu)
	}

	if explicit != 0 {
		return explicit, nil
	}

	return mtu, nil
}

// prepareExitLocked writes the exit tunnel and its permits once the entry is verified: the hop
// namespace's route to the exit server, looked up as the exit's socket will send, must leave through the
// entry's wg0 from one of the entry's addresses; that address is the one the input permit admits.
// The caller must hold manager.mu exclusively.
func (b *ManagedTunnelBackend) prepareExitLocked(ctx context.Context, r *managedRoute, d *routeDraft) (*managedTunnel, hopPermits, error) {
	exit, err := b.newTunnelLocked(ctx, r.lab, d.exitCfg, d.exitPlan)
	if err != nil {
		return nil, hopPermits{}, err
	}

	exit.generation, exit.route = r.generation, r

	route, err := b.lookupUnderlayLocked(ctx, r.hop, d.exitPlan.endpoint, exit.mark)
	if err != nil {
		return nil, hopPermits{}, fmt.Errorf("exit route lookup: %w", err)
	}

	if _, ours := r.entry.network.address(route.source); !ours || route.dev != labWGInterface {
		return nil, hopPermits{}, fmt.Errorf("%w: the exit server is not routed through the entry tunnel", ErrManagedNetworkDrift)
	}

	if exit.network.mtu, err = hopTunnelMTU(route.mtu, d.exitCfg.mtu); err != nil {
		return nil, hopPermits{}, err
	}

	return exit, hopPermits{mark: exit.mark, exit: d.exitPlan.endpoint, entry: route.source}, nil
}

// verifyExitPathLocked: the hop namespace holds no process, and its route to the exit server leaves
// through wg0 from the address the input permit admits. The caller must hold manager.mu.
func (b *ManagedTunnelBackend) verifyExitPathLocked(ctx context.Context, r *managedRoute) error {
	busy, err := b.sealed.manager.hasProcessesLocked(ctx, r.hop)
	if err != nil {
		return fmt.Errorf("hop process inventory: %w", err)
	}

	if busy {
		return fmt.Errorf("%w: %s", ErrNetNSBusy, r.hop)
	}

	route, err := b.lookupUnderlayLocked(ctx, r.hop, r.permits.exit, r.permits.mark)
	if err != nil || !r.permits.valid() || route.dev != labWGInterface || route.source != r.permits.entry {
		return fmt.Errorf("%w: exit path", ErrManagedNetworkDrift)
	}

	return nil
}
