package agent

import (
	"context"
	"errors"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

var (
	errRouteRolledBack      = errors.New("managed route failed and was rolled back")
	errRouteCleanupDeferred = errors.New("the route's cleanup needs the topology lock: CleanupStage removes it")
	errRouteTunnel          = errors.New("the lab's tunnel belongs to a route: probe it through the route")
)

// managedRoute is a lab's two-hop route (docs/ROUTE-TOPOLOGY.md): the entry tunnel in the hop namespace,
// tracked under the hop's name, and the exit tunnel in the lab, tracked under the lab's. Both share the
// route's generation and are faulted together.
//
// Locking: the route's tunnels' faulted, linkRemoved, deleteIssued and deletedIn are guarded by the LAB's
// guard with manager.mu's read lock, or by the write lock; nothing takes the hop namespace's guard, since
// every public method refuses a name that is not a lab's. Route membership, a route's tunnels, plan and
// transports change only under the write lock.
type managedRoute struct {
	profileID  string // the profile the vault checked the route's stages under
	lab, hop   string
	generation string

	// The entry is tracked from the start; the exit from before the drop table, so both marks stay
	// reserved until the removal proves every object gone.
	entry, exit *managedTunnel

	dropTable  string
	dropIssued bool       // its creation ran
	permits    hopPermits // set just before they are installed

	// complete: the connect returned nil. Only a complete route serves.
	complete bool

	// plan is the transport plan the route was admitted under; transports holds the managed transport of
	// each relay hop it names. Only direct plans are admitted today, so it stays empty.
	plan       transport.RoutePlan
	transports map[transport.HopRole]transport.RouteTransport
}

// wireGuard is the route's WireGuard state for its retirement: Absent once both links were proven
// removed, which the removal re-proves on every attempt before it retires the route.
func (r *managedRoute) wireGuard() transport.ResourceState {
	if r.entry.linkRemoved && (r.exit == nil || r.exit.linkRemoved) {
		return transport.ResourcesAbsent
	}
	return transport.ResourcesUnknown
}

// ownsTransports: every transport is bound to this route's profile, lab and generation.
func (r *managedRoute) ownsTransports() bool {
	for _, hop := range r.transports {
		if hop.Owner.ProfileID != r.profileID || hop.Owner.LabNamespace != r.lab || hop.Owner.Generation != r.generation {
			return false
		}
	}
	return true
}

func (r *managedRoute) fault() {
	for _, t := range []*managedTunnel{r.entry, r.exit} {
		if t != nil {
			t.faulted = true
		}
	}
}

// The caller must hold manager.mu, either exclusively or with the lab's guard.
func (b *ManagedTunnelBackend) trackedRoute(lab string) *managedRoute {
	m := b.sealed.manager

	m.managedRecordsMu.RLock()
	defer m.managedRecordsMu.RUnlock()

	return b.routes[lab]
}

// labHeld keeps the sealed backend from deleting a lab whose route or tunnel is still tracked: its hop
// namespace or VM-namespace tables may remain. The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) labHeld(lab string) string {
	switch {
	case b.trackedRoute(lab) != nil:
		return "a route"
	case b.trackedTunnel(lab) != nil:
		return "a tunnel"
	default:
		return ""
	}
}

// verifyRouteLocked reads back both hops and the exit server's path through the entry. The caller must
// hold manager.mu, either exclusively or with the lab's guard.
func (b *ManagedTunnelBackend) verifyRouteLocked(ctx context.Context, r *managedRoute) error {
	if r.entry == nil || r.exit == nil {
		return ErrManagedTunnelUncertain
	}

	if err := b.verifyTunnelLocked(ctx, r.entry); err != nil {
		return err
	}

	if err := b.verifyExitPathLocked(ctx, r); err != nil {
		return err
	}

	return b.verifyTunnelLocked(ctx, r.exit)
}
