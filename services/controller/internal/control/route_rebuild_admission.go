package control

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/netip"
	"time"
)

var (
	ErrRouteRebuildExitChanged           = errors.New("rebuilt route has a different exit IPv4")
	ErrRouteRebuildIdentity              = errors.New("rebuilt route identity is invalid")
	ErrRouteRebuildRetirementUnconfirmed = errors.New("previous route retirement is not confirmed")
)

// The previous hold comes from the controller's trusted recovery workflow.
type routeRebuildConstraint struct {
	previous EgressReservation
	sameIP   bool
}

func (c *routeRebuildConstraint) validForTrust(trust ReservationContext) bool {
	if c == nil {
		return true
	}
	old := c.previous
	return validateStoredReservation(old) &&
		trust.Profile.DirectDoubleHop() && trust.Lab.Topology == TopologyDoubleHop &&
		trust.Helper.Interface >= LabRouteProbeInterface &&
		trust.Profile.ID == old.Owner.ProfileID &&
		trust.Runtime.ID == old.Owner.RuntimeID &&
		trust.Helper.HelperID == old.Owner.HelperEpoch &&
		trust.Runtime.PublicKeySHA256 == old.PublicKeySHA256 &&
		trust.Helper.PublicKeySHA256 == old.PublicKeySHA256 &&
		trust.Binding.Namespace != old.Owner.Namespace
}

func (c *routeRebuildConstraint) checkTarget(target LabMultiProbeTarget) error {
	if c == nil {
		return nil
	}
	old := c.previous
	if !target.Valid() || target.Topology != TopologyDoubleHop || target.Policy != LabRouteProbeOp ||
		target.ProfileID != old.Owner.ProfileID || target.RuntimeID != old.Owner.RuntimeID ||
		target.HelperID != old.Owner.HelperEpoch || target.PublicKeySHA256 != old.PublicKeySHA256 ||
		target.IdentIPv4 != old.IdentIPv4 || target.Namespace == old.Owner.Namespace ||
		target.TunnelGeneration == old.Owner.TunnelGeneration {
		return ErrRouteRebuildIdentity
	}
	return nil
}

func (c *routeRebuildConstraint) checkExit(ip netip.Addr) error {
	if c == nil {
		return nil
	}
	if !validLabPublicIPv4(ip) {
		return ErrReservationCandidateInvalid
	}
	if c.sameIP && ip != c.previous.IPv4 {
		return ErrRouteRebuildExitChanged
	}
	return nil
}

// A validated replay removes active ownership only after matching a retirement receipt.
// Check the exact previous record, including the Exit IP used by SameIP.
func (s *reservationJournalState) checkRouteRebuildHistory(c *routeRebuildConstraint) error {
	if c == nil {
		return nil
	}
	if s == nil || s.registry == nil || s.seenIDs == nil || s.seenOwners == nil {
		return ErrReservationUnavailable
	}
	old := c.previous
	if !validateStoredReservation(old) {
		return ErrRouteRebuildIdentity
	}
	digest, seen := s.seenIDs[old.ID]
	if _, ownerSeen := s.seenOwners[old.Owner]; !seen || !ownerSeen {
		return ErrRouteRebuildRetirementUnconfirmed
	}
	raw, err := json.Marshal(normalizeReservationRecord(old))
	if err != nil || digest != sha256.Sum256(raw) {
		return ErrRouteRebuildIdentity
	}
	if _, active := s.registry.byID[old.ID]; active {
		return ErrRouteRebuildRetirementUnconfirmed
	}
	if _, active := s.registry.byOwner[old.Owner]; active {
		return ErrRouteRebuildRetirementUnconfirmed
	}
	if _, active := s.registry.byProfile[old.Owner.ProfileID]; active {
		return ErrReservationProfileHeld
	}
	return nil
}

// ReserveRebuiltRouteEgress admits the rebuilt route after the trusted recovery workflow releases
// the previous hold. It produces only a reservation.
func (a *ReservationAuthority) ReserveRebuiltRouteEgress(ctx context.Context, transport ReservationTransport,
	signer LabSigner, trust ReservationContext, previous EgressReservation, sameIP bool,
) (EgressReservation, error) {
	journal, err := a.journal()
	if err != nil {
		return EgressReservation{}, err
	}
	if trust.Runtime.PublicKeySHA256 != a.info.PublicKeySHA256 || previous.PublicKeySHA256 != a.info.PublicKeySHA256 {
		return EgressReservation{}, ErrReservationAuthorityMismatch
	}
	constraint := &routeRebuildConstraint{previous: previous, sameIP: sameIP}
	return reserveVerifiedEgressWithConstraintAt(ctx, journal, transport, signer, trust, constraint, time.Now)
}

// ReserveAndPrepareRebuiltRouteEgress prepares the exact live hold admitted by this attempt.
// A preparation failure leaves the new durable reservation in the result and journal.
func (a *ReservationAuthority) ReserveAndPrepareRebuiltRouteEgress(ctx context.Context, transport LeasePreparationTransport,
	signer LabSigner, trust ReservationContext, previous EgressReservation, sameIP bool,
) (PreparedEgressResult, error) {
	return a.reserveAndPrepareRebuiltRouteAt(ctx, transport, signer, trust, previous, sameIP, time.Now)
}

func (a *ReservationAuthority) reserveAndPrepareRebuiltRouteAt(ctx context.Context, transport LeasePreparationTransport,
	signer LabSigner, trust ReservationContext, previous EgressReservation, sameIP bool, now func() time.Time,
) (PreparedEgressResult, error) {
	if !trust.Profile.DirectDoubleHop() || trust.Helper.Interface < LabRouteTrafficInterface || !preparationTopologyAllowed(trust) {
		return PreparedEgressResult{}, ErrReservationCandidateInvalid
	}
	if _, ok := transport.(RouteReservationTransport); !ok {
		return PreparedEgressResult{}, ErrReservationUnavailable
	}
	constraint := &routeRebuildConstraint{previous: previous, sameIP: sameIP}
	return a.reserveAndPrepareWithConstraintAt(ctx, transport, signer, trust, constraint, now)
}
