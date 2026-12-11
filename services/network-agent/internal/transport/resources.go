package transport

type ResourceDemand struct {
	WireGuardSlots int
	RelayHops      int
}

func (p RoutePlan) ResourceDemand(registry *Registry) (ResourceDemand, error) {
	if err := p.Validate(registry); err != nil {
		return ResourceDemand{}, err
	}

	result := ResourceDemand{WireGuardSlots: 1}
	if p.Entry.Kind == KindRelay {
		result.RelayHops++
	}
	if p.Topology == TopologyDoubleHop {
		result.WireGuardSlots++
		if p.Exit.Kind == KindRelay {
			result.RelayHops++
		}
	}
	return result, nil
}
