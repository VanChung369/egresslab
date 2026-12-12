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

// RetireRoute retires the transport of every relay hop in plan once the route's WireGuard resources are
// Absent; each must then inspect Absent under its owner. Anything else, a missing or extra transport
// included, keeps the reservation.
func RetireRoute(ctx context.Context, plan RoutePlan, wireGuard ResourceState, transports map[HopRole]RouteTransport) error {
	relays, valid := plan.relayRoles()
	if wireGuard != ResourcesAbsent || !valid || len(transports) != len(relays) {
		return ErrTransportRetirementUnconfirmed
	}
	var errs []error
	for _, role := range relays {
		hop, found := transports[role]
		if !found || hop.Owner.Role != role {
			errs = append(errs, ErrInvalidOwner)
			continue
		}
		errs = append(errs, Retire(ctx, hop.Instance, hop.Owner))
	}
	if err := errors.Join(errs...); err != nil {
		return errors.Join(ErrTransportRetirementUnconfirmed, err)
	}
	return nil
}

// relayRoles names the hops the plan runs through a relay, under the role each is resolved as; a plan
// whose shape or hop configs are invalid names none and is refused.
func (p RoutePlan) relayRoles() ([]HopRole, bool) {
	roles, configs := []HopRole{RoleSingle}, []Config{p.Entry}
	switch {
	case p.Topology == TopologyDoubleHop:
		roles, configs = []HopRole{RoleEntry, RoleExit}, []Config{p.Entry, p.Exit}
	case p.Topology != TopologySingleHop || p.Exit != (Config{}):
		return nil, false
	}
	var relays []HopRole
	for i, cfg := range configs {
		if cfg.validate() != nil {
			return nil, false
		}
		if cfg.Kind == KindRelay {
			relays = append(relays, roles[i])
		}
	}
	return relays, true
}
