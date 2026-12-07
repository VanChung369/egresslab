package agent

import (
	"errors"
	"net/netip"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

var (
	ErrRouteEvidenceInvalid   = errors.New("invalid route evidence")
	ErrRouteEgressNotDistinct = errors.New("entry and exit egress addresses are equal")
)

// routeEntryObservation records diagnostic evidence without pinning application egress.
type routeEntryObservation struct {
	generation string
	consensus  managedProbeConsensus
	startedAt  time.Time
	finishedAt time.Time
}

type routeEgressObservation struct {
	generation string
	entryIPv4  netip.Addr
	exitIPv4   netip.Addr
	observedAt time.Time
}

// combineRouteEgressObservations expects two independently verified observations. Source consensus,
// handshake and clock validation remain the responsibility of their respective probes.
func combineRouteEgressObservations(entry routeEntryObservation, exit ManagedMultiProbeObservation) (
	routeEgressObservation, error,
) {
	if !helperauth.ValidTunnelGeneration(entry.generation) || entry.generation != exit.TunnelGeneration ||
		len(entry.consensus.sourceIDs) < minManagedProbeSources || len(exit.Sources) < minManagedProbeSources {
		return routeEgressObservation{}, ErrRouteEvidenceInvalid
	}
	entryIP, err := parseCandidateIPv4(entry.consensus.ipv4.String())
	if err != nil {
		return routeEgressObservation{}, ErrRouteEvidenceInvalid
	}
	exitIP, err := parseCandidateIPv4(exit.IPv4.String())
	if err != nil {
		return routeEgressObservation{}, ErrRouteEvidenceInvalid
	}

	if !routeEvidenceWithinInterval(entry.startedAt, entry.finishedAt, entry.consensus.observedAt) ||
		!routeEvidenceWithinInterval(exit.StartedAt, exit.FinishedAt, exit.ObservedAt) ||
		exit.StartedAt.Before(entry.finishedAt) || exit.FinishedAt.Sub(entry.startedAt) > maxManagedVerificationSpan {
		return routeEgressObservation{}, ErrRouteEvidenceInvalid
	}
	if entryIP == exitIP {
		return routeEgressObservation{}, ErrRouteEgressNotDistinct
	}
	// Entry precedes exit, so its observation time is the freshness bound for the pair.
	return routeEgressObservation{
		generation: entry.generation,
		entryIPv4:  entryIP,
		exitIPv4:   exitIP,
		observedAt: entry.consensus.observedAt,
	}, nil
}

func routeEvidenceWithinInterval(startedAt, finishedAt, observedAt time.Time) bool {
	return !startedAt.IsZero() && !finishedAt.IsZero() && !observedAt.IsZero() &&
		!observedAt.Before(startedAt) && !observedAt.After(finishedAt)
}
