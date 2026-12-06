package agent

import (
	"context"
	"fmt"
	"strings"
)

// Preflight is the sealed lab backend's recovery gate, except that a tracked tunnel's underlay table and
// a tracked route's exit drop table are not leftovers; every tracked tunnel and route must also verify
// against the kernel. It never cleans, faults or disconnects anything; a failed firewall readback still
// marks that namespace's firewall drifted, as every firewall check does. The caller must not hold
// manager.mu.
func (b *ManagedTunnelBackend) Preflight(ctx context.Context) error {
	b.sealed.manager.mu.Lock()
	defer b.sealed.manager.mu.Unlock()

	return b.preflightLocked(ctx)
}

// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) preflightLocked(ctx context.Context) error {
	items, err := b.sealed.scanPreflightLocked(ctx)
	if err != nil {
		return err
	}

	if err := b.sealed.checkPreflightItemsLocked(items, b.ownsUnderlayLocked); err != nil {
		return err
	}

	if err := b.verifyManagedInventoryLocked(ctx, items); err != nil {
		return fmt.Errorf("%w: %w", ErrRecoveryRequired, err)
	}

	return ctx.Err()
}

// ownsUnderlayLocked is the first attribution only; verifyManagedInventoryLocked checks the rest.
func (b *ManagedTunnelBackend) ownsUnderlayLocked(item LabRecoveryItem) bool {
	if item.Kind != "underlay_table" || item.State != LabStateKeptTable {
		return false
	}

	for _, r := range b.routes {
		if r.dropTable == item.Name {
			return true
		}
	}

	for namespace, t := range b.tunnels {
		installed, confirmed := b.vpn.underlay[namespace]
		_, owned := b.sealed.manager.owned[namespace]

		if owned && confirmed && t.table == item.Name && installed.table == t.table && installed.mark == t.mark {
			return true
		}
	}

	return false
}

// managedScan is the recovery scan's namespaces and VM-namespace tables, each listed once.
type managedScan struct {
	namespaces, tables map[string]bool
}

func newManagedScan(items []LabRecoveryItem) (managedScan, error) {
	scan := managedScan{namespaces: make(map[string]bool), tables: make(map[string]bool)}

	for _, item := range items {
		var seen map[string]bool

		switch item.Kind {
		case "namespace":
			seen = scan.namespaces
		case "underlay_table":
			seen = scan.tables
		default:
			continue
		}

		if seen[item.Name] {
			return managedScan{}, fmt.Errorf("duplicate %s %s", item.Kind, item.Name)
		}

		seen[item.Name] = true
	}

	return scan, nil
}

// verifyManagedInventoryLocked opens no traffic, probes nothing and cleans nothing. The caller holds
// manager.mu exclusively.
func (b *ManagedTunnelBackend) verifyManagedInventoryLocked(ctx context.Context, items []LabRecoveryItem) error {
	scan, err := newManagedScan(items)
	if err != nil {
		return err
	}

	if err := b.verifyOwnedNamespacesLocked(ctx, scan); err != nil {
		return err
	}

	if err := b.verifyRecordsLocked(scan); err != nil {
		return err
	}

	// The kernel's actual configuration, a route's once through its exit; nothing is faulted here.
	for ns, t := range b.tunnels {
		if t.route != nil && t.route.entry == t {
			continue
		}

		if err := b.verifyConfiguredLocked(ctx, t); err != nil {
			return fmt.Errorf("verify existing tunnel %s: %w", ns, err)
		}
	}

	// A managed link never stays in the root namespace.
	outside, err := b.listLinksLocked(ctx, "")
	if err != nil {
		return err
	}

	for _, link := range outside {
		if tunnelLinkPattern.MatchString(link.Name) || strings.HasPrefix(link.Alias, managedTunnelAliasPrefix) {
			return fmt.Errorf("unexpected root tunnel link %s", link.Name)
		}
	}

	return nil
}

// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) verifyOwnedNamespacesLocked(ctx context.Context, scan managedScan) error {
	for ns := range b.sealed.manager.owned {
		if !scan.namespaces[ns] {
			return fmt.Errorf("owned namespace %s missing", ns)
		}

		if lab, isHop := labOfHop(ns); isHop && b.routes[lab] == nil {
			return fmt.Errorf("hop namespace %s has no route", ns)
		}

		if b.tunnels[ns] == nil {
			if err := b.sealed.requireOnlyLoopbackLocked(ctx, ns); err != nil {
				return err
			}
		}
	}

	return nil
}

// verifyRecordsLocked: every tunnel and route consistent with its kernel names, with no mark,
// generation or table shared except a route's generation by its two tunnels. The caller holds
// manager.mu exclusively.
func (b *ManagedTunnelBackend) verifyRecordsLocked(scan managedScan) error {
	marks := make(map[uint32]bool)
	generations := make(map[string]*managedRoute)
	tables := make(map[string]bool)
	underlays := 0

	for lab, r := range b.routes {
		if err := b.verifyRouteRecordLocked(lab, r, scan); err != nil {
			return err
		}

		tables[r.dropTable] = true
	}

	for ns, t := range b.tunnels {
		if err := b.verifyTunnelRecordLocked(ns, t, scan); err != nil {
			return err
		}

		owner, shared := generations[t.generation]
		if marks[t.mark] || shared && (owner == nil || owner != t.route) || !t.isExit() && tables[t.table] {
			return fmt.Errorf("shared mark, generation or table for %s", ns)
		}

		marks[t.mark], generations[t.generation] = true, t.route

		if !t.isExit() {
			tables[t.table] = true
			underlays++
		}
	}

	if underlays != len(b.vpn.underlay) {
		return fmt.Errorf("tunnel and underlay records disagree")
	}

	return nil
}

// verifyTunnelRecordLocked checks one tunnel against its namespace: owned and present, its mark, alias
// and generation, and its underlay table, or for an exit none. The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) verifyTunnelRecordLocked(ns string, t *managedTunnel, scan managedScan) error {
	if t == nil || t.namespace != ns || t.unusable() {
		return fmt.Errorf("uncertain tunnel %s", ns)
	}

	if _, owned := b.sealed.manager.owned[ns]; !owned || !scan.namespaces[ns] {
		return fmt.Errorf("tunnel namespace %s is not owned or missing", ns)
	}

	if !b.inTrackedRouteLocked(ns, t) {
		return fmt.Errorf("tunnel %s and its route disagree", ns)
	}

	expectedMark, err := tunnelMark(t.rootName)
	if err != nil || t.mark != expectedMark || t.mark == 0 || t.generation == "" ||
		t.alias != managedTunnelAliasPrefix+ns+":"+t.rootName {
		return fmt.Errorf("invalid mark, generation or alias for %s", ns)
	}

	policy, hasUnderlay := b.vpn.underlay[ns]

	if t.isExit() {
		if t.table != "" || hasUnderlay {
			return fmt.Errorf("exit tunnel %s holds an underlay table", ns)
		}

		return nil
	}

	expectedTable, err := tunnelTableName(ns)
	if err != nil || t.table != expectedTable || !scan.tables[t.table] || !hasUnderlay || policy.table != t.table ||
		policy.mark != t.mark || policy.endpoint != t.peer.endpoint {
		return fmt.Errorf("underlay ownership mismatch for %s", ns)
	}

	return nil
}

// inTrackedRouteLocked: a route's tunnel is its tracked route's entry in the hop namespace or its exit
// in the lab; any other tunnel belongs to no route and is not in a hop namespace. The caller holds
// manager.mu.
func (b *ManagedTunnelBackend) inTrackedRouteLocked(ns string, t *managedTunnel) bool {
	r := t.route
	if r == nil {
		_, isHop := labOfHop(ns)
		return !isHop
	}

	return b.routes[r.lab] == r && (r.entry == t && ns == r.hop || r.exit == t && ns == r.lab)
}
