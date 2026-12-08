package control

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// RouteValidationReport records the evidence used by one monitored reservation attempt.
type RouteValidationReport struct {
	AuthorityID string               `json:"authority_id"`
	Reservation EgressReservation    `json:"reservation"`
	Prepared    LabPreparedLeaseInfo `json:"prepared_lease"`
	Evidence    LabRouteProbeInfo    `json:"evidence"`

	ProbeMilliseconds       int64 `json:"probe_ms"`
	CandidateMilliseconds   int64 `json:"candidate_ms"`
	PreparationMilliseconds int64 `json:"preparation_ms"`
	TotalMilliseconds       int64 `json:"total_ms"`

	ActivationAllowed bool `json:"activation_allowed"`
	NetworkReady      bool `json:"network_ready"`
}

// This transport records diagnostics for one attempt. The underlying workflow still validates and signs.
type routeValidationTransport struct {
	LeasePreparationTransport
	RouteReservationTransport

	evidence            LabRouteProbeInfo
	probeDuration       time.Duration
	candidateDuration   time.Duration
	preparationDuration time.Duration
}

var (
	_ LeasePreparationTransport = (*routeValidationTransport)(nil)
	_ RouteReservationTransport = (*routeValidationTransport)(nil)
)

func (t *routeValidationTransport) ProbeEgressRoute(ctx context.Context, profileID, namespace string,
	capability LabCapability,
) (LabRouteProbeInfo, error) {
	started := time.Now()
	result, err := t.RouteReservationTransport.ProbeEgressRoute(ctx, profileID, namespace, capability)
	t.probeDuration = time.Since(started)
	if err != nil {
		return LabRouteProbeInfo{}, err
	}
	t.evidence = result
	t.evidence.Entry.Sources = slices.Clone(result.Entry.Sources)
	t.evidence.Exit.Sources = slices.Clone(result.Exit.Sources)
	return result, nil
}

func (t *routeValidationTransport) ReserveRouteEgressCandidate(ctx context.Context, profileID, namespace string,
	capability LabCapability,
) (LabCandidateInfo, error) {
	started := time.Now()
	result, err := t.RouteReservationTransport.ReserveRouteEgressCandidate(ctx, profileID, namespace, capability)
	t.candidateDuration = time.Since(started)
	return result, err
}

func (t *routeValidationTransport) PrepareEgressLease(ctx context.Context, profileID, namespace string,
	capability LabCapability,
) (LabPreparedLeaseInfo, error) {
	started := time.Now()
	result, err := t.LeasePreparationTransport.PrepareEgressLease(ctx, profileID, namespace, capability)
	t.preparationDuration = time.Since(started)
	return result, err
}

func (a *ReservationAuthority) ValidateMonitoredRoute(ctx context.Context, transport LeasePreparationTransport,
	signer LabSigner, trust ReservationContext,
) (RouteValidationReport, error) {
	return a.validateMonitoredRouteAt(ctx, transport, signer, trust, time.Now)
}

func (a *ReservationAuthority) validateMonitoredRouteAt(ctx context.Context, transport LeasePreparationTransport,
	signer LabSigner, trust ReservationContext, now func() time.Time,
) (RouteValidationReport, error) {
	if ctx == nil || transport == nil || signer == nil || !trust.Profile.DirectDoubleHop() || !preparationTopologyAllowed(trust) {
		return RouteValidationReport{}, ErrReservationCandidateInvalid
	}
	route, ok := transport.(RouteReservationTransport)
	if !ok {
		return RouteValidationReport{}, ErrReservationUnavailable
	}
	capture := &routeValidationTransport{LeasePreparationTransport: transport, RouteReservationTransport: route}
	started := time.Now()
	result, err := a.reserveAndPrepareRouteEgressAt(ctx, capture, signer, trust, now)
	if err != nil {
		return RouteValidationReport{}, err
	}
	total := time.Since(started)
	hold, prepared, probe := result.Reservation, result.PreparedLease, capture.evidence
	if probe.ProfileID != hold.Owner.ProfileID || probe.Namespace != hold.Owner.Namespace ||
		probe.Topology != TopologyDoubleHop || probe.TunnelGeneration != hold.Owner.TunnelGeneration ||
		probe.AttemptNonce != hold.EvidenceNonce || probe.Entry.IPv4 == probe.Exit.IPv4 ||
		probe.Exit.IPv4 != hold.IPv4 || !probe.ObservedAt.Equal(hold.ObservedAt) ||
		prepared.Topology != TopologyDoubleHop || prepared.ReservationID != hold.ID || prepared.EvidenceNonce != probe.AttemptNonce {
		return RouteValidationReport{}, fmt.Errorf("%w: reservation %s: validation report mismatch", ErrReservationStateUncertain, hold.ID)
	}
	return RouteValidationReport{
		AuthorityID: a.Info().ID, Reservation: hold, Prepared: prepared, Evidence: probe,
		ProbeMilliseconds: capture.probeDuration.Milliseconds(), CandidateMilliseconds: capture.candidateDuration.Milliseconds(),
		PreparationMilliseconds: capture.preparationDuration.Milliseconds(), TotalMilliseconds: total.Milliseconds(),
	}, nil
}
