package transport

import (
	"context"
	"errors"
)

// RouteTransport is the managed transport of one relay hop and the owner it must retire under.
type RouteTransport struct {
	Instance ManagedInstance
	Owner    Owner
}

// relayHop is a hop the plan runs through a relay: its role and its config.
type relayHop struct {
	role   HopRole
	config Config
}

// RetireRoute retires the transport of every relay hop in plan once the route's WireGuard resources are
// Absent. Every transport is first checked against its hop, and one that does not match stops nothing;
// each must then inspect Absent under its owner. Anything else keeps the reservation.
func RetireRoute(ctx context.Context, plan RoutePlan, wireGuard ResourceState, transports map[HopRole]RouteTransport) error {
	hops, valid := plan.relayHops()
	if wireGuard != ResourcesAbsent || !valid || len(transports) != len(hops) {
		return ErrTransportRetirementUnconfirmed
	}
	for _, hop := range hops {
		if err := transports[hop.role].mismatch(hop, transports[hops[0].role].Owner); err != nil {
			return errors.Join(ErrTransportRetirementUnconfirmed, err)
		}
	}
	var errs []error
	for _, hop := range hops {
		t := transports[hop.role]
		errs = append(errs, Retire(ctx, t.Instance, t.Owner))
	}
	if err := errors.Join(errs...); err != nil {
		return errors.Join(ErrTransportRetirementUnconfirmed, err)
	}
	return nil
}

// mismatch is why t is not hop's transport: an instance bound to hop's config and to t's owner, which is
// route's but for hop's role.
func (t RouteTransport) mismatch(hop relayHop, route Owner) error {
	route.Role = hop.role
	switch {
	case t.Instance == nil || t.Owner.Role != hop.role:
		return ErrInvalidOwner
	case t.Owner != route || t.Instance.Binding().Config() != hop.config:
		return ErrOwnershipMismatch
	default:
		return t.Instance.Binding().RequireOwner(t.Owner)
	}
}

// relayHops names the hops the plan runs through a relay, under the role each is resolved as; a plan
// whose shape or hop configs are invalid names none and is refused.
func (p RoutePlan) relayHops() ([]relayHop, bool) {
	hops := []relayHop{{RoleSingle, p.Entry}}
	switch {
	case p.Topology == TopologyDoubleHop:
		hops = []relayHop{{RoleEntry, p.Entry}, {RoleExit, p.Exit}}
	case p.Topology != TopologySingleHop || p.Exit != (Config{}):
		return nil, false
	}
	var relays []relayHop
	for _, hop := range hops {
		if hop.config.validate() != nil {
			return nil, false
		}
		if hop.config.Kind == KindRelay {
			relays = append(relays, hop)
		}
	}
	return relays, true
}
