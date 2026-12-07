package agent

import (
	"errors"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

var (
	ErrRouteEvidenceInvalid   = errors.New("invalid route evidence")
	ErrRouteEgressNotDistinct = errors.New("entry and exit egress addresses are equal")
)

type routeEgressObservation struct {
	generation string
	entry      ManagedMultiProbeObservation
	exit       ManagedMultiProbeObservation
	observedAt time.Time
}

// combineRouteEgressObservations expects two independently verified observations. Source consensus,
// handshake and clock validation remain the responsibility of their respective probes.
func combineRouteEgressObservations(entry, exit ManagedMultiProbeObservation) (
	routeEgressObservation, error,
) {
	if !helperauth.ValidTunnelGeneration(entry.TunnelGeneration) || entry.TunnelGeneration != exit.TunnelGeneration ||
		len(entry.Sources) < minManagedProbeSources || len(exit.Sources) < minManagedProbeSources {
		return routeEgressObservation{}, ErrRouteEvidenceInvalid
	}
	entryIP, err := parseCandidateIPv4(entry.IPv4.String())
	if err != nil {
		return routeEgressObservation{}, ErrRouteEvidenceInvalid
	}
	exitIP, err := parseCandidateIPv4(exit.IPv4.String())
	if err != nil {
		return routeEgressObservation{}, ErrRouteEvidenceInvalid
	}

	if !routeEvidenceWithinInterval(entry.StartedAt, entry.FinishedAt, entry.ObservedAt) ||
		!routeEvidenceWithinInterval(exit.StartedAt, exit.FinishedAt, exit.ObservedAt) ||
		exit.StartedAt.Before(entry.FinishedAt) || exit.FinishedAt.Sub(entry.StartedAt) > maxManagedVerificationSpan {
		return routeEgressObservation{}, ErrRouteEvidenceInvalid
	}
	if entryIP == exitIP {
		return routeEgressObservation{}, ErrRouteEgressNotDistinct
	}
	// Entry precedes exit, so its observation time is the freshness bound for the pair.
	return routeEgressObservation{
		generation: entry.TunnelGeneration,
		entry:      entry,
		exit:       exit,
		observedAt: entry.ObservedAt,
	}, nil
}

func routeEvidenceWithinInterval(startedAt, finishedAt, observedAt time.Time) bool {
	return !startedAt.IsZero() && !finishedAt.IsZero() && !observedAt.IsZero() &&
		!observedAt.Before(startedAt) && !observedAt.After(finishedAt)
}
