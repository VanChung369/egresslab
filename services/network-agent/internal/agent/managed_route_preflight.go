package agent

import "fmt"

// verifyRouteRecordLocked: a complete route under its lab's names, both tunnels tracked and pointing back
// at it with its generation, its drop table and namespaces present and owned, and its permits naming
// the exit's mark and server and one of the entry's addresses. The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) verifyRouteRecordLocked(lab string, r *managedRoute, scan managedScan) error {
	hop, hopErr := hopNamespaceFor(lab)
	drop, dropErr := exitDropTableName(lab)
	_, labOwned := b.sealed.manager.owned[lab]
	_, hopOwned := b.sealed.manager.owned[hop]

	if hopErr != nil || dropErr != nil || r == nil || !r.complete || r.lab != lab || r.hop != hop || r.dropTable != drop ||
		!labOwned || !hopOwned || !scan.namespaces[hop] || !scan.tables[drop] {
		return fmt.Errorf("incomplete or inconsistent route for %s", lab)
	}

	e, x := r.entry, r.exit
	if e == nil || x == nil || b.tunnels[hop] != e || b.tunnels[lab] != x || e.route != r || x.route != r ||
		e.generation != r.generation || x.generation != r.generation {
		return fmt.Errorf("route %s and its tunnels disagree", lab)
	}

	p := r.permits
	if _, ours := e.network.address(p.entry); !p.valid() || !ours || p.mark != x.mark || p.exit != x.peer.endpoint {
		return fmt.Errorf("route %s permits disagree with its tunnels", lab)
	}

	return nil
}
