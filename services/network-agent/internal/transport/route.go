package transport

import "errors"

type Topology string

const (
	TopologySingleHop Topology = "single_hop"
	TopologyDoubleHop Topology = "double_hop"
)

var ErrInvalidRoutePlan = errors.New("invalid transport route plan")

type RoutePlan struct {
	Topology Topology
	Entry    Config
	Exit     Config
}

func DirectSingleHopPlan() RoutePlan {
	return RoutePlan{Topology: TopologySingleHop, Entry: DirectConfig()}
}

func DirectDoubleHopPlan() RoutePlan {
	return RoutePlan{Topology: TopologyDoubleHop, Entry: DirectConfig(), Exit: DirectConfig()}
}

func (p RoutePlan) Validate(r *Registry) error {
	switch p.Topology {
	case TopologySingleHop:
		if p.Exit != (Config{}) {
			return ErrInvalidRoutePlan
		}
		_, err := r.Resolve(p.Entry, RoleSingle)
		return err

	case TopologyDoubleHop:
		if _, err := r.Resolve(p.Entry, RoleEntry); err != nil {
			return err
		}
		_, err := r.Resolve(p.Exit, RoleExit)
		return err

	default:
		return ErrInvalidRoutePlan
	}
}

func (p RoutePlan) RequireDirect(r *Registry, expected Topology) error {
	if p.Topology != expected {
		return ErrInvalidRoutePlan
	}
	if err := p.Validate(r); err != nil {
		return err
	}
	if !p.Entry.IsDirect() {
		return ErrUnsupportedAdapter
	}
	if p.Topology == TopologyDoubleHop && !p.Exit.IsDirect() {
		return ErrUnsupportedAdapter
	}
	return nil
}
