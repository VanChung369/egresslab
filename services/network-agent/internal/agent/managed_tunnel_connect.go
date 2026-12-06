package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// connectConfig is connectConfigLocked for the low-level tests, without the preflight.
func (b *ManagedTunnelBackend) connectConfig(ctx context.Context, namespace string, cfg *ImportedWireGuardConfig) error {
	b.sealed.manager.mu.Lock()
	defer b.sealed.manager.mu.Unlock()

	return b.connectConfigLocked(ctx, namespace, cfg)
}

// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) connectConfigLocked(ctx context.Context, namespace string, cfg *ImportedWireGuardConfig) error {
	plan, err := planManagedVPNTunnel(cfg)
	if err != nil {
		return err
	}

	if err := b.requireFreeLocked(namespace); err != nil {
		return err
	}

	if err := b.requireConnectableLocked(ctx, namespace); err != nil {
		return err
	}

	// Resolved once, before any kernel change: the underlay, the peer and the expected peer state use
	// this pinned address, and VerifyLab never resolves again.
	if plan.endpoint, err = resolveManagedEndpoint(ctx, cfg.endpointHost, cfg.endpointPort, b.lookupEndpoint); err != nil {
		return fmt.Errorf("%w: %w", ErrManagedUnderlayUnavailable, err)
	}

	tunnel, err := b.newTunnelLocked(ctx, namespace, cfg, plan)
	if err != nil {
		return err
	}

	if cfg.mtu == 0 {
		if tunnel.network.mtu, err = b.managedTunnelMTULocked(ctx, plan.endpoint, tunnel.mark); err != nil {
			return fmt.Errorf("%w: %w", ErrManagedUnderlayUnavailable, err)
		}
	}

	if tunnel.table, err = underlayTableName(namespace); err != nil {
		return err
	}

	if tunnel.generation, err = newManagedTunnelGeneration(); err != nil {
		return err
	}

	if err := b.verifyRootTablesLocked(ctx); err != nil {
		return err
	}

	// Tracked before the first kernel change, so a failure can never forget what was created, and
	// its mark stays reserved even if the underlay install is never confirmed.
	b.trackLocked(tunnel)

	return b.rollBackOnErrorLocked(tunnel, b.connectKernelLocked(ctx, tunnel, cfg, plan))
}

// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) rollBackOnErrorLocked(t *managedTunnel, err error) error {
	if err == nil {
		return nil
	}

	t.faulted = true

	cleanupCtx, cancel := context.WithTimeout(context.Background(), managedTunnelCleanupTimeout)
	defer cancel()

	if cleanupErr := b.disconnectLocked(cleanupCtx, t); cleanupErr != nil {
		return errors.Join(ErrManagedTunnelUncertain, err, cleanupErr)
	}

	return fmt.Errorf("managed tunnel failed and was rolled back: %w", err)
}

// requireFreeLocked refuses a namespace that holds a tunnel or route: busy while it serves, uncertain
// when it is faulted or a route is partial. The caller must hold manager.mu.
func (b *ManagedTunnelBackend) requireFreeLocked(namespace string) error {
	if t := b.tunnels[namespace]; t != nil {
		if t.unusable() {
			return ErrManagedTunnelUncertain
		}

		return ErrManagedTunnelBusy
	}

	if b.routes[namespace] != nil {
		return ErrManagedTunnelUncertain
	}

	return nil
}

// requireConnectableLocked: an owned, sealed lab holding only lo with IPv6 off, and no tunnel link in
// the VM namespace. The caller must hold manager.mu.
func (b *ManagedTunnelBackend) requireConnectableLocked(ctx context.Context, namespace string) error {
	if err := b.sealed.requireOnlyLoopbackLocked(ctx, namespace); err != nil {
		return err
	}

	if err := b.sealed.firewall.requireSealedPolicyLocked(ctx, namespace); err != nil {
		return err
	}

	if err := b.sealed.verifyIPv6Locked(ctx, namespace, false); err != nil {
		return err
	}

	// Recovery does not inventory root WireGuard links yet, so refuse while any could be ours. That
	// includes a tracked tunnel's link stuck there: after a failed "link add" it has the name but no
	// alias, so nothing proves whose it is.
	outside, err := b.listLinksLocked(ctx, "")
	if err != nil {
		return err
	}

	for _, link := range outside {
		if tunnelLinkPattern.MatchString(link.Name) || strings.HasPrefix(link.Alias, managedTunnelAliasPrefix) {
			return fmt.Errorf("%w: tunnel link %s in the VM namespace", ErrRecoveryRequired, link.Name)
		}
	}

	return nil
}

// newTunnelLocked draws a link name and mark and writes the expected peer and network state, all from
// the vault config, before anything is created. Table and generation are the caller's.
// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) newTunnelLocked(
	ctx context.Context,
	namespace string,
	cfg *ImportedWireGuardConfig,
	plan vpnTunnelPlan,
) (*managedTunnel, error) {
	network, err := newManagedNetworkPolicy(cfg, plan)
	if err != nil {
		return nil, err
	}

	link, mark, err := b.allocateLinkLocked()
	if err != nil {
		return nil, err
	}

	peer, err := b.newPeerPolicyLocked(ctx, cfg, plan)
	if err != nil {
		return nil, err
	}

	return &managedTunnel{
		namespace: namespace,
		rootName:  link,
		alias:     managedTunnelAliasPrefix + namespace + ":" + link,
		mark:      mark,
		peer:      peer,
		network:   network,
	}, nil
}

// verifyRootTablesLocked reads back every tracked tunnel's VM-namespace table, last before a connect's
// first kernel change: the preflight accepted them by name, but an unconfirmed install may have left a
// table it missed, and a table changed under a known name could drop the new tunnel's packets.
// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) verifyRootTablesLocked(ctx context.Context) error {
	for namespace, t := range b.tunnels {
		table, err := t.table, error(nil)

		if t.isExit() {
			table = t.route.dropTable
			err = b.vpn.verifyExitDropLocked(ctx, table, t.mark)
		} else {
			err = b.vpn.verifyUnderlayTableLocked(ctx, namespace)
		}

		if err != nil {
			return fmt.Errorf("%w: underlay table %s: %w", ErrRecoveryRequired, table, err)
		}
	}

	return nil
}

// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) trackLocked(t *managedTunnel) {
	if b.tunnels == nil {
		b.tunnels = make(map[string]*managedTunnel)
	}

	b.tunnels[t.namespace] = t
}
