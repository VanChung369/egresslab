package helperipc

import (
	"context"
	"errors"
	"net/netip"
)

// ErrRouteMonitorGenerationMismatch reports an explicit backend contradiction of a route's generation.
var ErrRouteMonitorGenerationMismatch = errors.New("route monitor generation mismatch")

// RouteMonitorTunnelBackend verifies both hops and observes the pinned exit.
type RouteMonitorTunnelBackend interface {
	ProbeMonitoredRouteExit(ctx context.Context, namespace, generation string, expectedIPv4 netip.Addr,
		overlay *MonitorTrafficOverlay) (MultiProbeObservation, error)
}

// NewRouteMonitorLifecycleWithSlots explicitly provisions controlled route lease preparation and monitoring.
func NewRouteMonitorLifecycleWithSlots(backend LabBackend, tunnels GenerationProbeTunnelBackend,
	routeProbes RouteProbeTunnelBackend, monitor RouteMonitorTunnelBackend, slots int,
) (*LabLifecycle, error) {
	if monitor == nil {
		return nil, errLabUnavailable
	}
	l, err := NewRouteProbeLifecycleWithSlots(backend, tunnels, routeProbes, slots)
	if err != nil {
		return nil, err
	}
	l.routeMonitor = monitor
	return l, nil
}

func (l *LabLifecycle) routeMonitorEnabled() bool {
	return l.routeProbeOperationEnabled() && l.routeMonitor != nil
}
