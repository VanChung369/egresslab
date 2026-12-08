package helperipc

// NewRouteTrafficLifecycleWithSlots provisions Double-hop proxy traffic on the existing timed gate.
func NewRouteTrafficLifecycleWithSlots(backend LabBackend, tunnels GenerationProbeTunnelBackend,
	routeProbes RouteProbeTunnelBackend, monitor RouteMonitorTunnelBackend, slots int,
) (*LabLifecycle, error) {
	if _, ok := tunnels.(trafficWindowBackend); !ok {
		return nil, errLabUnavailable
	}
	l, err := NewRouteMonitorLifecycleWithSlots(backend, tunnels, routeProbes, monitor, slots)
	if err != nil {
		return nil, err
	}
	l.routeApplicationTraffic = true
	return l, nil
}

func (l *LabLifecycle) routeTrafficEnabled() bool {
	if l == nil || !l.routeApplicationTraffic || !l.routeMonitorEnabled() {
		return false
	}
	_, ok := l.generationProbes.(trafficWindowBackend)
	return ok
}

// applicationTrafficAllowed checks topology provisioning. Each caller still authorizes its own lease.
func (l *LabLifecycle) applicationTrafficAllowed(state *profileTunnelState) bool {
	return l != nil && state != nil && (!state.doubleHop || l.routeTrafficEnabled())
}
