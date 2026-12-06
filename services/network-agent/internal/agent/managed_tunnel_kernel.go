package agent

import (
	"context"
	"errors"
	"fmt"
)

// connectKernelLocked creates and configures t's link. The caller must hold manager.mu and track t.
func (b *ManagedTunnelBackend) connectKernelLocked(
	ctx context.Context,
	t *managedTunnel,
	cfg *ImportedWireGuardConfig,
	plan vpnTunnelPlan,
) error {
	l := b.vpn
	ns := t.namespace

	// An exit's socket stays in its hop namespace: its VM-namespace policy is the drop table, installed
	// with the hop permits before this.
	if !t.isExit() {
		underlay := underlayTunnel{table: t.table, mark: t.mark, endpoint: plan.endpoint}
		t.tableIssued = true

		if err := l.installUnderlayLocked(ctx, ns, underlay); err != nil {
			return fmt.Errorf("install underlay policy: %w", err)
		}
	}

	if err := b.createLinkLocked(ctx, t); err != nil {
		return err
	}

	if err := b.requireInPlaceLocked(ctx, t); err != nil {
		return err
	}

	t.linkSeen = true

	// Only now is the link wg0 in its namespace: it is still down and has no peer.
	if err := b.sealed.disableIPv6Locked(ctx, ns, true); err != nil {
		return err
	}

	if err := b.applyDefaultMTULocked(ctx, t, cfg); err != nil {
		return fmt.Errorf("configure default MTU: %w", err)
	}

	beforePeer := func(ctx context.Context) error { return b.beforePeerLocked(ctx, t) }

	if err := l.configureVPNLinkLocked(ctx, ns, cfg, plan, t.mark, beforePeer); err != nil {
		return err
	}

	return b.verifyTunnelLocked(ctx, t)
}

// linkSteps make t's link wg0 in its namespace. A single-hop tunnel and an entry are created in the VM
// namespace, where their socket stays; an exit from its hop namespace straight into the lab, so its
// socket is in the hop namespace and its link never there (docs/ROUTE-TOPOLOGY.md).
func (t *managedTunnel) linkSteps() [][]string {
	if t.isExit() {
		return [][]string{
			{"-n", t.route.hop, "link", "add", t.rootName, "netns", t.namespace, "type", "wireguard"},
			{"-n", t.namespace, "link", "set", "dev", t.rootName, "alias", t.alias},
			{"-n", t.namespace, "link", "set", t.rootName, "name", labWGInterface},
		}
	}

	return [][]string{
		{"link", "add", t.rootName, "type", "wireguard"},
		{"link", "set", "dev", t.rootName, "alias", t.alias},
		{"link", "set", t.rootName, "netns", t.namespace},
		{"-n", t.namespace, "link", "set", t.rootName, "name", labWGInterface},
	}
}

// The caller must hold manager.mu exclusively.
func (b *ManagedTunnelBackend) createLinkLocked(ctx context.Context, t *managedTunnel) error {
	for i, step := range t.linkSteps() {
		err := b.vpn.ip(ctx, step...)

		// Whatever "link add" returned, a link it created for a route is attributed by its ifindex
		// until its alias is set; a stale ifindex could later match another link. A single-hop tunnel
		// keeps the stricter rule: an unaliased link is left for recovery.
		switch {
		case i == 0 && t.route != nil:
			err = errors.Join(err, b.captureLinkIndexLocked(ctx, t, err == nil))
		case i == 1 && err == nil:
			t.index = 0
		}

		if err != nil {
			return fmt.Errorf("create tunnel link: %w", err)
		}
	}

	return nil
}

// captureLinkIndexLocked reads the inventory of the namespace "link add" created t's link in, with its
// own timeout, so a cancelled request still records what exists. Before the add that namespace held no
// link of t's name: the VM namespace's scan refused any tunnel link, and an exit's lab held only lo.
// A link the add reported created is seen even if the inventory misses it, so it cannot vanish unnoticed.
// The caller must hold manager.mu exclusively.
func (b *ManagedTunnelBackend) captureLinkIndexLocked(ctx context.Context, t *managedTunnel, created bool) error {
	t.linkSeen = t.linkSeen || created

	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), netNSCommandTimeout)
	defer cancel()

	links, err := b.listLinksLocked(readCtx, t.createdIn())
	if t.indexUnread = err != nil; err != nil {
		return err
	}

	for _, link := range links {
		if link.Name != t.rootName {
			continue
		}

		if link.Alias != "" || link.LinkInfo.Kind != "wireguard" {
			return fmt.Errorf("%w: unexpected link %s", ErrManagedTunnelUncertain, link.Name)
		}

		t.index, t.linkSeen = link.Index, true

		return nil
	}

	if created {
		return fmt.Errorf("%w: created link %s not found", ErrManagedTunnelUncertain, t.rootName)
	}

	return nil
}

// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) requireInPlaceLocked(ctx context.Context, t *managedTunnel) error {
	location, err := b.locateLocked(ctx, t)
	if err != nil {
		return err
	}

	if location == nil || location.namespace != t.namespace || location.name != labWGInterface {
		return fmt.Errorf("%w: tunnel link is not wg0 in %s", ErrManagedTunnelUncertain, t.namespace)
	}

	return nil
}
