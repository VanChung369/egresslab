package control

import (
	"context"
	"time"
)

func preparationTopologyAllowed(trust ReservationContext) bool {
	if trust.Profile.SingleHop() {
		return trust.Lab.Topology == ""
	}
	return trust.Profile.DirectDoubleHop() &&
		trust.Lab.Topology == TopologyDoubleHop &&
		trust.Helper.Interface >= LabRouteMonitorInterface
}

// ReserveAndPrepareRouteEgress reserves the exit and prepares a monitored lease in one
// controlled operation. It grants no application traffic.
func (a *ReservationAuthority) ReserveAndPrepareRouteEgress(ctx context.Context, transport LeasePreparationTransport,
	signer LabSigner, trust ReservationContext,
) (PreparedEgressResult, error) {
	return a.reserveAndPrepareRouteEgressAt(ctx, transport, signer, trust, time.Now)
}

func (a *ReservationAuthority) reserveAndPrepareRouteEgressAt(ctx context.Context, transport LeasePreparationTransport,
	signer LabSigner, trust ReservationContext, now func() time.Time,
) (PreparedEgressResult, error) {
	if !trust.Profile.DirectDoubleHop() || !preparationTopologyAllowed(trust) {
		return PreparedEgressResult{}, ErrReservationCandidateInvalid
	}
	if _, ok := transport.(RouteReservationTransport); !ok {
		return PreparedEgressResult{}, ErrReservationUnavailable
	}
	return a.reserveAndPrepareTopologyAt(ctx, transport, signer, trust, now)
}
