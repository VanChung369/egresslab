package agent

import (
	"context"
	"net/netip"
)

// ProbeMonitoredRouteExit checks both hops and observes only the exit of a pinned route generation.
func (b *ManagedTunnelBackend) ProbeMonitoredRouteExit(ctx context.Context, namespace, generation string,
	expectedIPv4 netip.Addr, overlay *MonitorTrafficOverlay,
) (ManagedMultiProbeObservation, error) {
	var empty ManagedMultiProbeObservation
	if !labNamePattern.MatchString(namespace) || generation == "" {
		return empty, ErrManagedTunnelGenerationMismatch
	}
	if _, err := parseCandidateIPv4(expectedIPv4.String()); err != nil {
		return empty, err
	}

	release, err := b.sealed.manager.lockProbeNamespace(ctx, namespace)
	if err != nil {
		return empty, err
	}
	defer release()

	route := b.trackedRoute(namespace)
	if route == nil || !route.complete || route.entry == nil || route.exit == nil {
		return empty, ErrManagedTunnelUncertain
	}
	if route.generation != generation || route.entry.generation != generation || route.exit.generation != generation {
		return empty, ErrManagedTunnelGenerationMismatch
	}
	if route.entry.route != route || route.exit.route != route || b.trackedTunnel(namespace) != route.exit ||
		route.entry.unusable() || route.exit.unusable() || route.entry.expectedIPv4.IsValid() ||
		route.exit.expectedIPv4 != expectedIPv4 {
		return empty, ErrManagedTunnelUncertain
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}

	return b.probeConfiguredMultiLocked(ctx, namespace, generation, overlay, nil, func(observation ManagedMultiProbeObservation) error {
		if observation.TunnelGeneration != generation {
			return ErrManagedTunnelGenerationMismatch
		}
		if observation.IPv4 != expectedIPv4 {
			return ErrManagedStickyIPChanged
		}
		return nil
	})
}
