package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

// removeRouteLocked takes the route apart in the order of docs/ROUTE-TOPOLOGY.md: exit link, drop table,
// entry link, entry underlay table, hop namespace. Each object is proven gone by a fresh inventory, never
// by a command's result; one that is not stops the removal, and the faulted route stays tracked for the
// next attempt, which resumes. The hop permits are not removed: once the exit link is gone no socket
// carries the exit's mark, and deleting the hop namespace deletes its ruleset.
// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) removeRouteLocked(ctx context.Context, r *managedRoute) error {
	r.fault()

	steps := []func() error{
		func() error { return b.reconcileRouteNamesLocked(ctx, r) },
		func() error { return b.removeRouteLinkLocked(ctx, r, r.exit) },
		func() error { return b.removeRootTableLocked(ctx, b.dropTableOf(r)) },
		func() error { return b.removeRouteLinkLocked(ctx, r, r.entry) },
		func() error { return b.removeRootTableLocked(ctx, b.underlayTableOf(r.entry)) },
		func() error { return b.removeHopLocked(ctx, r.hop) },
		// Neither link came back while the rest went: the entry is never nil.
		func() error { _, err := b.locateRouteLinkLocked(ctx, r, r.entry); return err },
	}

	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}

	return b.retireRouteLocked(ctx, r)
}

// removeRouteLinkLocked deletes t's link wherever it is found. The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) removeRouteLinkLocked(ctx context.Context, r *managedRoute, t *managedTunnel) error {
	if t == nil {
		return nil
	}

	// Run even for a link already removed: a resumed attempt proves it has not come back.
	location, err := b.locateRouteLinkLocked(ctx, r, t)
	if err != nil || t.linkRemoved {
		return err
	}

	if location != nil {
		if err := b.deleteRouteLinkLocked(ctx, r, t, location); err != nil {
			return err
		}
	}

	// A link missing without a "link del" of ours, or only because the namespace that delete ran in is
	// no longer listed, proves nothing, even with that namespace proven dead: the kernel drops the nsid
	// before it tears devices down, so the link's socket may still send and its root tables stay.
	listed := slices.Contains(b.routeNamespacesLocked(r), t.deletedIn)
	if t.linkSeen && (!t.deleteIssued || !listed) {
		return fmt.Errorf("%w: tunnel link vanished", ErrManagedTunnelUncertain)
	}

	t.linkRemoved = true

	return nil
}

// deleteRouteLinkLocked deletes t's link found at location. The command's result proves nothing either
// way: a fresh inventory decides. The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) deleteRouteLinkLocked(ctx context.Context, r *managedRoute, t *managedTunnel, location *managedLinkLocation) error {
	// deleteIssued records a "link del" that may have run, so one that cannot start is not issued.
	if err := ctx.Err(); err != nil {
		return err
	}

	t.deleteIssued, t.deletedIn = true, location.namespace

	args := []string{"link", "del", "dev", location.name}
	if location.namespace != "" {
		args = append([]string{"-n", location.namespace}, args...)
	}

	deleteErr := b.vpn.ip(ctx, args...)

	location, err := b.locateRouteLinkLocked(ctx, r, t)
	if err != nil {
		return errors.Join(err, deleteErr)
	}

	if location != nil {
		return errors.Join(fmt.Errorf("%w: tunnel link still present", ErrManagedTunnelUncertain), deleteErr)
	}

	return nil
}

// reconcileRouteNamesLocked runs before any inventory lists links by the route's names: a lab or hop
// that lost its name or holds another namespace retires, and the removal goes on only once that
// namespace is proven dead, its links with it. The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) reconcileRouteNamesLocked(ctx context.Context, r *managedRoute) error {
	m := b.sealed.manager

	for _, name := range []string{r.lab, r.hop} {
		if _, owned := m.owned[name]; owned {
			state, err := m.nameStateLocked(ctx, name, true)
			if err != nil {
				return err
			}

			if state == nameSame {
				continue
			}

			m.retireLocked(name)
		}

		if err := m.requireDeadLocked(ctx, name); err != nil {
			return err
		}
	}

	return nil
}

// locateRouteLinkLocked finds t's link in the VM namespace, or the lab or hop namespace while owned,
// and refuses a link of either hop that was already proven removed. The caller holds manager.mu
// exclusively.
func (b *ManagedTunnelBackend) locateRouteLinkLocked(ctx context.Context, r *managedRoute, t *managedTunnel) (*managedLinkLocation, error) {
	var found *managedLinkLocation

	for _, namespace := range b.routeNamespacesLocked(r) {
		links, err := b.listLinksLocked(ctx, namespace)
		if err != nil {
			return nil, err
		}

		for _, link := range links {
			owner, err := r.classify(link, namespace)
			if err != nil {
				return nil, err
			}

			// An attempt that resumes skips a hop it removed: its link must not come back meanwhile.
			if owner != nil && owner.linkRemoved {
				return nil, fmt.Errorf("%w: removed tunnel link reappeared", ErrManagedTunnelUncertain)
			}

			if owner == t && found != nil {
				return nil, fmt.Errorf("%w: tunnel link found twice", ErrManagedTunnelUncertain)
			}

			if owner == t {
				found = &managedLinkLocation{namespace: namespace, name: link.Name}
			}
		}
	}

	return found, nil
}

// routeNamespacesLocked: where the route's links are listed, the VM namespace and the lab or hop while
// owned. The caller holds manager.mu.
func (b *ManagedTunnelBackend) routeNamespacesLocked(r *managedRoute) []string {
	namespaces := []string{""}
	for _, namespace := range []string{r.lab, r.hop} {
		if _, owned := b.sealed.manager.owned[namespace]; owned {
			namespaces = append(namespaces, namespace)
		}
	}

	return namespaces
}

// classify returns the route tunnel owning link: nil for lo, or for a VM-namespace device with neither
// hop's name nor alias; an error for anything else, which nothing attributes.
func (r *managedRoute) classify(link managedLink, namespace string) (*managedTunnel, error) {
	for _, t := range []*managedTunnel{r.entry, r.exit} {
		if t == nil {
			continue
		}

		if t.owns(link, namespace) {
			return t, nil
		}

		if link.Name == t.rootName || link.Alias == t.alias {
			return nil, fmt.Errorf("%w: cannot establish tunnel ownership", ErrManagedTunnelUncertain)
		}
	}

	if namespace == "" || link.Name == "lo" && link.Type == "loopback" {
		return nil, nil
	}

	return nil, fmt.Errorf("%w: unexpected device %s in %s", ErrManagedTunnelUncertain, link.Name, namespace)
}

// routeTable is a VM-namespace table of the route. ours reads it back against the route's rules.
type routeTable struct {
	name   string
	issued bool
	ours   func(context.Context) error
}

func (b *ManagedTunnelBackend) dropTableOf(r *managedRoute) routeTable {
	return routeTable{name: r.dropTable, issued: r.dropIssued, ours: func(ctx context.Context) error {
		return b.vpn.verifyExitDropLocked(ctx, r.dropTable, r.exit.mark)
	}}
}

func (b *ManagedTunnelBackend) underlayTableOf(t *managedTunnel) routeTable {
	rules := underlayTunnel{table: t.table, mark: t.mark, endpoint: t.peer.endpoint}

	return routeTable{name: t.table, issued: t.tableIssued, ours: func(ctx context.Context) error {
		return b.vpn.verifyUnderlayRulesLocked(ctx, rules)
	}}
}

// removeRootTableLocked deletes a table the route issued the creation of and that still holds the
// route's rules, and proves it gone with the table inventory. A table it never tried to create is not
// its own: it is left for the recovery gate. The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) removeRootTableLocked(ctx context.Context, table routeTable) error {
	present, err := b.rootTablePresentLocked(ctx, table.name)
	if err != nil || !present || !table.issued {
		return err
	}

	if err := table.ours(ctx); err != nil {
		return fmt.Errorf("%w: table %s is not the route's: %w", ErrManagedTunnelUncertain, table.name, err)
	}

	return b.deleteRootTableLocked(ctx, table.name)
}

// deleteRootTableLocked deletes a present table and lets the table inventory, not the delete's report,
// say whether it is gone. The caller holds manager.mu exclusively, or its read lock with the guard of
// the table's namespace.
func (b *ManagedTunnelBackend) deleteRootTableLocked(ctx context.Context, table string) error {
	deleteErr := b.removeUnderlayTable(ctx, table)

	present, err := b.rootTablePresentLocked(ctx, table)
	if err != nil {
		return errors.Join(err, deleteErr)
	}

	if present {
		return errors.Join(fmt.Errorf("%w: table %s still present", ErrManagedTunnelUncertain, table), deleteErr)
	}

	return nil
}

// The caller holds manager.mu exclusively, or its read lock with the guard of the table's namespace.
func (b *ManagedTunnelBackend) rootTablePresentLocked(ctx context.Context, table string) (bool, error) {
	recovery := b.sealed.recovery
	if recovery == nil || recovery.env.listTables == nil {
		return false, errors.New("no table inventory")
	}

	tables, err := recovery.env.listTables(ctx)

	return slices.Contains(tables, table), err
}

// removeHopLocked deletes the hop namespace while it is owned, or settles it while retiring; it is gone
// once it is neither and its name is free. A present namespace that is not owned is never touched. The
// caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) removeHopLocked(ctx context.Context, hop string) error {
	_, retiring := b.sealed.manager.retiring[hop]
	if _, owned := b.sealed.manager.owned[hop]; owned || retiring {
		if err := b.sealed.deleteHopLocked(ctx, hop); err != nil {
			return err
		}
	}

	present, err := b.sealed.manager.exists(hop)
	if err != nil {
		return err
	}

	if present {
		return fmt.Errorf("%w: hop namespace %s present but not owned", ErrManagedTunnelUncertain, hop)
	}

	return nil
}

// retireRouteLocked forgets the route and both tunnels together, once its WireGuard links and every
// managed transport of its own are proven gone (transport.RetireRoute); anything less keeps the route,
// and with it the reservation. The caller holds manager.mu exclusively, so membership cannot change.
func (b *ManagedTunnelBackend) retireRouteLocked(ctx context.Context, r *managedRoute) error {
	if b.routes[r.lab] != r || b.tunnels[r.hop] != r.entry || b.tunnels[r.lab] != r.exit {
		return ErrManagedTunnelUncertain
	}
	if !r.ownsTransports() {
		return fmt.Errorf("%w: %w", ErrManagedTunnelUncertain, transport.ErrOwnershipMismatch)
	}
	if err := transport.RetireRoute(ctx, r.plan, r.wireGuard(), r.transports); err != nil {
		return fmt.Errorf("%w: %w", ErrManagedTunnelUncertain, err)
	}

	m := b.sealed.manager

	m.managedRecordsMu.Lock()
	defer m.managedRecordsMu.Unlock()

	delete(b.routes, r.lab)
	delete(b.tunnels, r.lab)
	delete(b.tunnels, r.hop)
	delete(b.vpn.underlay, r.hop)

	return nil
}

// cleanupRouteAttempt removes expected under the write lock, unless another cleanup already did; a
// route or tunnel that replaced it is left alone.
func (b *ManagedTunnelBackend) cleanupRouteAttempt(ctx context.Context, expected *managedRoute) error {
	unlock, err := b.lockTopology(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	current := b.trackedRoute(expected.lab)

	switch {
	case current == nil && b.trackedTunnel(expected.lab) == nil:
		return nil
	case current != expected:
		return fmt.Errorf("%w: route cleanup ownership changed", ErrManagedTunnelUncertain)
	}

	return b.removeRouteLocked(ctx, current)
}
