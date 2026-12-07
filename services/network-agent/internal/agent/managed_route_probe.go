package agent

import (
	"context"
	"errors"
	"fmt"
)

// ProbeConfiguredRouteForGeneration is for the trusted helper adapter, after IPC authorization.
func (b *ManagedTunnelBackend) ProbeConfiguredRouteForGeneration(ctx context.Context, namespace, generation string) (
	entry, exit ManagedMultiProbeObservation, err error,
) {
	result, err := b.probeRouteEgress(ctx, namespace, generation)
	if err != nil {
		return ManagedMultiProbeObservation{}, ManagedMultiProbeObservation{}, err
	}
	return result.entry, result.exit, nil
}

// probeRouteEntryLocked observes entry egress under the route's lab guard and manager read lock.
func (b *ManagedTunnelBackend) probeRouteEntryLocked(
	ctx context.Context, route *managedRoute, clock *routeProbeClock,
) (ManagedMultiProbeObservation, error) {
	config := b.multiProbe
	if config == nil || config.entryRun == nil {
		return ManagedMultiProbeObservation{}, ErrManagedProbeUnavailable
	}
	sources, err := managedProbeHTTPSources(config.identPin)
	if err != nil {
		return ManagedMultiProbeObservation{}, err
	}
	specs := make([]managedProbeSourceSpec, 0, len(sources))
	samples := make([]managedProbeSample, 0, len(sources))
	evidence := make([]ManagedProbeSourceObservation, 0, len(sources))
	for _, source := range sources {
		specs = append(specs, source.managedProbeSourceSpec)
		if err := ctx.Err(); err != nil {
			return ManagedMultiProbeObservation{}, err
		}
		if err := b.verifyConfiguredLocked(ctx, route.exit); err != nil {
			return ManagedMultiProbeObservation{}, err
		}
		if err := b.requireIdleProbeNamespaceLocked(ctx, route.lab); err != nil {
			return ManagedMultiProbeObservation{}, err
		}
		if err := b.verifyRouteSelectionLocked(ctx, route.entry, source.destination); err != nil {
			return ManagedMultiProbeObservation{}, err
		}

		var sample managedProbeSample
		err := b.sealed.firewall.withHopProbeWindowLocked(ctx, route.hop, route.permits, source.destination,
			func(probeCtx context.Context) error {
				body, err := config.entryRun(probeCtx, route.hop, source)
				if err != nil {
					return err
				}
				ip, err := parseManagedProbeBody(source, body)
				if err != nil {
					return err
				}
				if len(samples) > 0 && ip != samples[0].ipv4 {
					return ErrManagedProbeIPMismatch
				}
				if err := probeCtx.Err(); err != nil {
					return err
				}
				observedAt, err := clock.stamp()
				if err != nil {
					return err
				}
				sample = managedProbeSample{sourceID: source.id, ipv4: ip, observedAt: observedAt}
				return nil
			})
		if err != nil {
			return ManagedMultiProbeObservation{}, fmt.Errorf("entry source %s: %w", source.id, err)
		}
		if err := b.verifyConfiguredLocked(ctx, route.exit); err != nil {
			return ManagedMultiProbeObservation{}, err
		}
		samples = append(samples, sample)
		evidence = append(evidence, ManagedProbeSourceObservation{
			Source: source.id, DestinationIPv4: source.destination, IPv4: sample.ipv4, ObservedAt: sample.observedAt,
		})
	}

	// Use the same checked clock for the entry handshake and source observations.
	raw, err := b.vpn.runWG(ctx, route.hop, nil, "show", labWGInterface, "latest-handshakes")
	if err != nil {
		return ManagedMultiProbeObservation{}, errors.Join(ErrManagedHandshake, ctx.Err())
	}
	finishedAt, err := clock.stamp()
	if err != nil {
		return ManagedMultiProbeObservation{}, err
	}
	handshake, err := parseManagedHandshake(raw, route.entry.peer.peerPublicKey, finishedAt)
	if err != nil {
		return ManagedMultiProbeObservation{}, err
	}
	consensus, err := verifyManagedProbeConsensus(specs, samples, clock.startedAt, finishedAt)
	if err != nil {
		return ManagedMultiProbeObservation{}, err
	}
	if err := ctx.Err(); err != nil {
		return ManagedMultiProbeObservation{}, err
	}
	return ManagedMultiProbeObservation{
		TunnelGeneration: route.generation,
		IPv4:             consensus.ipv4,
		StartedAt:        clock.startedAt,
		FinishedAt:       finishedAt,
		ObservedAt:       consensus.observedAt,
		HandshakeAt:      handshake,
		Sources:          evidence,
	}, nil
}

// probeRouteEgress verifies combined evidence without authorizing a reservation, lease or traffic.
// The entry runner is provisioned only in tests until helper integration is reviewed.
func (b *ManagedTunnelBackend) probeRouteEgress(ctx context.Context, lab, generation string) (routeEgressObservation, error) {
	if !labNamePattern.MatchString(lab) {
		return routeEgressObservation{}, ErrManagedTunnelUncertain
	}
	if generation == "" {
		return routeEgressObservation{}, ErrManagedTunnelGenerationMismatch
	}
	release, err := b.sealed.manager.lockProbeNamespace(ctx, lab)
	if err != nil {
		return routeEgressObservation{}, err
	}
	defer release()

	config := b.multiProbe
	if config == nil || config.run == nil || config.entryRun == nil {
		return routeEgressObservation{}, ErrManagedProbeUnavailable
	}
	route := b.trackedRoute(lab)
	if route == nil || !route.complete || route.entry == nil || route.exit == nil ||
		route.entry.unusable() || route.exit.unusable() {
		return routeEgressObservation{}, ErrManagedTunnelUncertain
	}
	if route.generation != generation || route.entry.generation != generation || route.exit.generation != generation {
		return routeEgressObservation{}, ErrManagedTunnelGenerationMismatch
	}
	if err := ctx.Err(); err != nil {
		return routeEgressObservation{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, maxManagedVerificationSpan)
	defer cancel()
	clock := newRouteProbeClock(config.clock)
	checkBudget := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		now, err := clock.stamp()
		if err != nil {
			return err
		}
		if now.Sub(clock.startedAt) > maxManagedVerificationSpan {
			return ErrRouteEvidenceInvalid
		}
		return nil
	}
	fault := func(err error) error {
		route.fault()
		return errors.Join(ErrManagedProbeFailed, ErrManagedTunnelUncertain, errRouteCleanupDeferred, err)
	}
	entry, err := b.probeRouteEntryLocked(ctx, route, clock)
	if err != nil {
		return routeEgressObservation{}, fault(err)
	}
	if err := checkBudget(); err != nil {
		return routeEgressObservation{}, fault(err)
	}

	var combined routeEgressObservation
	_, err = b.probeConfiguredMultiLocked(ctx, lab, generation, nil, clock.read, func(exit ManagedMultiProbeObservation) error {
		if err := checkBudget(); err != nil {
			return err
		}
		var err error
		combined, err = combineRouteEgressObservations(entry, exit)
		return err
	})
	if err != nil {
		if clock.err != nil && !errors.Is(err, clock.err) {
			return routeEgressObservation{}, fault(errors.Join(err, clock.err))
		}
		return routeEgressObservation{}, err
	}
	return combined, nil
}
