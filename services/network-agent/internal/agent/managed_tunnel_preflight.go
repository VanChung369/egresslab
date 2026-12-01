package agent

import (
	"context"
	"fmt"
	"strings"
)

// Preflight is the sealed lab backend's recovery gate, over one hold of manager.mu, except that a
// tracked tunnel's underlay table is not a leftover. Every tracked tunnel must then verify against
// the kernel, and nothing unverified may remain: a new lab or tunnel is admitted only beside
// verified ones. It never cleans, faults or disconnects anything. The caller must not hold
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

// ownsUnderlayLocked is the first attribution only: a table named after a tracked tunnel with a
// confirmed install, in an owned namespace. verifyManagedInventoryLocked checks the rest. The caller
// must hold manager.mu.
func (b *ManagedTunnelBackend) ownsUnderlayLocked(item LabRecoveryItem) bool {
	if item.Kind != "underlay_table" || item.State != LabStateKeptTable {
		return false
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

// verifyManagedInventoryLocked checks the scan against the backend's records in both directions, and
// every tracked tunnel against the kernel. It opens no traffic, probes nothing and cleans nothing.
// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) verifyManagedInventoryLocked(ctx context.Context, items []LabRecoveryItem) error {
	namespaces := make(map[string]bool)
	tables := make(map[string]bool)

	for _, item := range items {
		switch item.Kind {
		case "namespace":
			if namespaces[item.Name] {
				return fmt.Errorf("duplicate namespace %s", item.Name)
			}

			namespaces[item.Name] = true

		case "underlay_table":
			if tables[item.Name] {
				return fmt.Errorf("duplicate underlay table %s", item.Name)
			}

			tables[item.Name] = true
		}
	}

	for ns := range b.sealed.manager.owned {
		if !namespaces[ns] {
			return fmt.Errorf("owned namespace %s missing", ns)
		}

		if b.tunnels[ns] == nil {
			if err := b.sealed.requireOnlyLoopbackLocked(ctx, ns); err != nil {
				return err
			}
		}
	}

	if len(b.tunnels) != len(b.vpn.underlay) {
		return fmt.Errorf("tunnel and underlay records disagree")
	}

	marks := make(map[uint32]bool)
	generations := make(map[string]bool)

	for ns, t := range b.tunnels {
		if t == nil || t.namespace != ns || t.faulted || t.linkRemoved {
			return fmt.Errorf("uncertain tunnel %s", ns)
		}

		if _, owned := b.sealed.manager.owned[ns]; !owned {
			return fmt.Errorf("unowned tunnel namespace %s", ns)
		}

		if !namespaces[ns] || !tables[t.table] {
			return fmt.Errorf("missing resources for %s", ns)
		}

		expectedTable, err := underlayTableName(ns)
		if err != nil || t.table != expectedTable {
			return fmt.Errorf("invalid table identity for %s", ns)
		}

		expectedMark, err := tunnelMark(t.rootName)
		if err != nil || t.mark != expectedMark || t.mark == 0 || marks[t.mark] {
			return fmt.Errorf("invalid or shared mark for %s", ns)
		}

		if t.generation == "" || generations[t.generation] {
			return fmt.Errorf("invalid or shared generation for %s", ns)
		}

		if t.alias != managedTunnelAliasPrefix+ns+":"+t.rootName {
			return fmt.Errorf("invalid tunnel alias for %s", ns)
		}

		marks[t.mark] = true
		generations[t.generation] = true

		policy, exists := b.vpn.underlay[ns]
		if !exists || policy.table != t.table || policy.mark != t.mark {
			return fmt.Errorf("underlay ownership mismatch for %s", ns)
		}

		// The kernel's actual configuration; the tunnel is neither faulted nor disconnected here.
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
