package labops

import (
	"errors"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type ReservationListResult struct {
	Authority    control.ReservationAuthorityInfo `json:"authority"`
	Reservations []control.EgressReservation      `json:"reservations"`
	NetworkReady bool                             `json:"network_ready"`
}

// ReserveResult reports the durable hold and the prepared lease when preparation is supported.
type ReserveResult struct {
	AuthorityID       string                       `json:"authority_id"`
	Reservation       control.EgressReservation    `json:"reservation"`
	PreparedLease     control.LabPreparedLeaseInfo `json:"prepared_lease,omitzero"`
	State             string                       `json:"state"`
	ActivationAllowed bool                         `json:"activation_allowed"`
	NetworkReady      bool                         `json:"network_ready"`
}

type ReleaseResult struct {
	AuthorityID string `json:"authority_id"`

	control.ReleasedEgressResult

	State             string `json:"state"`
	ActivationAllowed bool   `json:"activation_allowed"`
	NetworkReady      bool   `json:"network_ready"`
}

// The controller's own codes; they are not helper codes.
const (
	CodeReservationBusy              = "RESERVATION_BUSY"
	CodeReservationUnavailable       = "RESERVATION_AUTHORITY_UNAVAILABLE"
	CodeReservationAuthorityExists   = "RESERVATION_AUTHORITY_EXISTS"
	CodeReservationAuthorityMismatch = "RESERVATION_AUTHORITY_MISMATCH"
	CodeReservationJournalCorrupt    = "RESERVATION_JOURNAL_CORRUPT"
	CodeReservationCollision         = "EGRESS_IP_COLLISION"
	CodeReservationHeld              = "EGRESS_RESERVATION_HELD"
	CodeReservationLimit             = "EGRESS_RESERVATION_LIMIT"
	CodeReservationExpired           = "EGRESS_CANDIDATE_EXPIRED"
	CodeReservationInvalid           = "INVALID_EGRESS_CANDIDATE"
	CodeLeasePreparationUnconfirmed  = "EGRESS_PREPARATION_UNCONFIRMED"

	CodeReservationNotFound           = "EGRESS_RESERVATION_NOT_FOUND"
	CodeReservationOwnerRetired       = "EGRESS_GENERATION_RETIRED"
	CodeReservationReleaseInvalid     = "INVALID_EGRESS_RELEASE"
	CodeLeaseRevocationUnconfirmed    = "EGRESS_REVOCATION_UNCONFIRMED"
	CodeReservationReleaseUnconfirmed = "EGRESS_RELEASE_UNCONFIRMED"

	CodeRuntimeMaintenancePending    = "RUNTIME_MAINTENANCE_PENDING"
	CodeRuntimeMaintenanceInvalid    = "RUNTIME_MAINTENANCE_INVALID"
	CodeRuntimeMaintenanceNotPending = "RUNTIME_MAINTENANCE_NOT_PENDING"
)

// An uncertain or committed-expired outcome stays STATE_UNCERTAIN, never "expired": the hold may be
// in the journal.
func ReservationError(err error) error {
	if err == nil {
		return nil
	}

	var code string

	switch {
	// After the durable commit: the hold exists whatever the cause, so never a plain refusal.
	case errors.Is(err, control.ErrLeasePreparationUnconfirmed):
		code = CodeLeasePreparationUnconfirmed
	case errors.Is(err, control.ErrReservationStateUncertain), errors.Is(err, control.ErrReservationCommittedExpired):
		code = labruntime.CodeStateUncertain
	case errors.Is(err, control.ErrMaintenanceNotPending):
		code = CodeRuntimeMaintenanceNotPending
	case errors.Is(err, control.ErrRuntimeMaintenancePending):
		code = CodeRuntimeMaintenancePending
	case errors.Is(err, control.ErrMaintenanceIdentityMismatch):
		code = CodeRuntimeMaintenanceInvalid
	// After the revocation was sent: list-reservations tells whether the hold stays, and a newly
	// approved release can confirm the retirement.
	case errors.Is(err, control.ErrReservationReleaseUnconfirmed):
		code = CodeReservationReleaseUnconfirmed
	case errors.Is(err, control.ErrLeaseRevocationUnconfirmed):
		code = CodeLeaseRevocationUnconfirmed
	case errors.Is(err, control.ErrReservationBusy):
		code = CodeReservationBusy
	case errors.Is(err, control.ErrReservationAuthorityExists):
		code = CodeReservationAuthorityExists
	case errors.Is(err, control.ErrReservationAuthorityMismatch):
		code = CodeReservationAuthorityMismatch
	case errors.Is(err, control.ErrReservationJournalCorrupt):
		code = CodeReservationJournalCorrupt
	// After corruption: a damaged journal names a retired owner or a missing hold as its cause.
	case errors.Is(err, control.ErrReservationReleaseInvalid):
		code = CodeReservationReleaseInvalid
	case errors.Is(err, control.ErrReservationNotFound):
		code = CodeReservationNotFound
	case errors.Is(err, control.ErrReservationOwnerRetired):
		code = CodeReservationOwnerRetired
	case errors.Is(err, control.ErrReservationIPCollision):
		code = CodeReservationCollision
	case errors.Is(err, control.ErrReservationOwnerHeld), errors.Is(err, control.ErrReservationProfileHeld):
		code = CodeReservationHeld
	case errors.Is(err, control.ErrReservationLimit):
		code = CodeReservationLimit
	case errors.Is(err, control.ErrReservationCandidateExpired):
		code = CodeReservationExpired
	case errors.Is(err, control.ErrReservationCandidateInvalid):
		code = CodeReservationInvalid
	case errors.Is(err, control.ErrReservationRuntimeChanged):
		code = labruntime.CodeRuntimeUntrusted
	case errors.Is(err, control.ErrReservationBindingChanged):
		code = labruntime.CodeOwnershipMismatch
	case errors.Is(err, control.ErrRuntimeStateBusy):
		code = labruntime.CodeLabBusy
	case errors.Is(err, control.ErrReservationUnavailable):
		code = CodeReservationUnavailable
	default:
		return err
	}

	return labruntime.Errorf(code, err.Error())
}

// reservationDependencies never initializes a key: the authority binds the key made earlier.
func (s *Session) reservationDependencies() (string, keystore.KeyStore, error) {
	if s.ReservationRoot == nil {
		return "", nil, control.ErrReservationUnavailable
	}

	root, err := s.ReservationRoot()
	if err != nil {
		return "", nil, errors.Join(control.ErrReservationUnavailable, err)
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return "", nil, err
	}

	return root, keys, nil
}

func (s *Session) OpenReservationAuthority() (*control.ReservationAuthority, keystore.KeyStore, error) {
	root, keys, err := s.reservationDependencies()
	if err != nil {
		return nil, nil, ReservationError(err)
	}

	authority, err := control.OpenReservationAuthority(root, keys)
	if err != nil {
		return nil, nil, ReservationError(err)
	}

	return authority, keys, nil
}

func (s *Session) InitReservations() (control.ReservationAuthorityInfo, error) {
	root, keys, err := s.reservationDependencies()
	if err != nil {
		return control.ReservationAuthorityInfo{}, ReservationError(err)
	}

	info, err := control.InitializeReservationAuthority(root, keys)
	if err != nil {
		return control.ReservationAuthorityInfo{}, ReservationError(err)
	}

	return info, nil
}

// ListReservations always answers an array for a healthy authority; a missing or damaged one is an
// error, never an empty list.
func (s *Session) ListReservations() (ReservationListResult, error) {
	authority, _, err := s.OpenReservationAuthority()
	if err != nil {
		return ReservationListResult{}, err
	}

	items, err := authority.List()
	if err != nil {
		return ReservationListResult{}, ReservationError(err)
	}

	return ReservationListResult{
		Authority:    authority.Info(),
		Reservations: append([]control.EgressReservation{}, items...),
	}, nil
}

type reservationMode uint8

const (
	reserveSingleHop reservationMode = iota
	reserveProfile
	reserveMonitoredRoute
)

// ReserveEgress reserves and prepares a single-hop lease for application and recovery flows.
func (s *Session) ReserveEgress(profileID, namespace string) (ReserveResult, error) {
	return s.reserveEgress(profileID, namespace, reserveSingleHop)
}

// ReserveProfileEgress is the CLI reservation operation. Double-hop admission stops at a durable hold.
func (s *Session) ReserveProfileEgress(profileID, namespace string) (ReserveResult, error) {
	return s.reserveEgress(profileID, namespace, reserveProfile)
}

// ReserveMonitoredRouteEgress prepares a Double-hop lease for validation without granting traffic.
func (s *Session) ReserveMonitoredRouteEgress(profileID, namespace string) (ReserveResult, error) {
	return s.reserveEgress(profileID, namespace, reserveMonitoredRoute)
}

// reserveEgress holds the profile's binding lock through the commit, as a lab's deletion does, so a
// cleanup never deletes the lab a reservation is being made on.
func (s *Session) reserveEgress(profileID, namespace string, mode reservationMode) (ReserveResult, error) {
	unlock, err := s.LockBinding(s.Ctx, profileID, s.longBindingWait())
	if err != nil {
		return ReserveResult{}, err
	}
	defer unlock()

	return s.reserveEgressLocked(profileID, namespace, mode)
}

// The caller holds the profile's binding lock.
func (s *Session) reserveEgressLocked(profileID, namespace string, mode reservationMode) (ReserveResult, error) {
	authority, keys, err := s.OpenReservationAuthority()
	if err != nil {
		return ReserveResult{}, err
	}

	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return ReserveResult{}, err
	}
	if mode == reserveMonitoredRoute && !profile.DirectDoubleHop() {
		return ReserveResult{}, labruntime.Errorf(CodeRouteUnsupported, "monitored lease preparation requires a direct double-hop profile")
	}

	var transport labruntime.HelperTransport
	if !profile.SingleHop() {
		if mode == reserveSingleHop || !profile.DirectDoubleHop() {
			return ReserveResult{}, RequireSingleHop(profile)
		}
		transport = s.Provider.Transport()
		if _, ok := transport.(control.RouteReservationTransport); !ok {
			return ReserveResult{}, labruntime.Errorf(CodeRouteUnsupported, "runtime transport does not support double-hop reservations")
		}
	}

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return ReserveResult{}, err
	}

	// The transport and the trusted runtime come from the same provider.
	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return ReserveResult{}, err
	}

	if err := RequireSigningRuntime(rt, info); err != nil {
		return ReserveResult{}, err
	}
	if mode == reserveMonitoredRoute && info.Interface < control.LabRouteMonitorInterface {
		return ReserveResult{}, labruntime.Errorf(CodeRouteUnsupported, "double-hop lease preparation requires helper interface 5 or later")
	}
	if profile.DirectDoubleHop() && info.Interface < control.LabRouteProbeInterface {
		return ReserveResult{}, labruntime.Errorf(CodeRouteUnsupported, "helper does not advertise double-hop reservation support")
	}

	if rt.PublicKeySHA256 != authority.Info().PublicKeySHA256 {
		return ReserveResult{}, ReservationError(control.ErrReservationAuthorityMismatch)
	}

	binding, exists := state.Binding(profileID)
	if !exists || binding.RuntimeID != rt.ID || binding.Namespace != namespace || binding.HelperEpoch != info.HelperID {
		return ReserveResult{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "missing or stale lab binding")
	}

	if transport == nil {
		transport = s.Provider.Transport()
	}

	labs, err := transport.ListLabs(s.Ctx)
	if err != nil {
		return ReserveResult{}, err
	}

	var lab control.LabInfo
	for _, item := range labs {
		if item.ProfileID == profileID {
			lab = item
			break
		}
	}

	switch {
	case lab.ProfileID == "":
		return ReserveResult{}, labruntime.Errorf(labruntime.CodeLabNotFound, "helper has no lab for this profile")
	case lab.Namespace != namespace:
		return ReserveResult{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "helper returned a different namespace")
	case lab.State != control.LabTunnelConfigured:
		return ReserveResult{}, labruntime.Errorf(labruntime.CodeLabFaulted, "reservation requires a configured tunnel")
	}

	trust := control.ReservationContext{Profile: profile, Binding: binding, Runtime: rt, Helper: info, Lab: lab,
		RuntimeStateDir: s.DataDir}
	if profile.DirectDoubleHop() && mode == reserveProfile {
		hold, err := authority.ReserveVerifiedEgress(s.Ctx, transport, keys, trust)
		if err != nil {
			return ReserveResult{}, ReservationError(err)
		}
		return ReserveResult{AuthorityID: authority.Info().ID, Reservation: hold, State: "reserved"}, nil
	}

	prepare := authority.ReserveAndPrepareEgress
	if mode == reserveMonitoredRoute {
		prepare = authority.ReserveAndPrepareRouteEgress
	}
	result, err := prepare(s.Ctx, transport, keys, trust)
	if err != nil {
		return ReserveResult{}, ReservationError(err)
	}

	return ReserveResult{
		AuthorityID:   authority.Info().ID,
		Reservation:   result.Reservation,
		PreparedLease: result.PreparedLease,
		State:         "prepared",
	}, nil
}

// ReleaseEgress revokes the exact generation of one durable hold and releases its address. It needs
// the runtime that holds it, selected by the provider, and that runtime's original helper epoch, but
// no surviving profile, binding or lab: a deleted lab is no proof of retirement, nor an obstacle.
func (s *Session) ReleaseEgress(reservationID string) (ReleaseResult, error) {
	return s.release(reservationID, false)
}

// RecoverEgress is ReleaseEgress asking a later helper epoch, after a reboot of the runtime.
func (s *Session) RecoverEgress(reservationID string) (ReleaseResult, error) {
	return s.release(reservationID, true)
}

func (s *Session) release(reservationID string, recovering bool) (ReleaseResult, error) {
	authority, keys, err := s.OpenReservationAuthority()
	if err != nil {
		return ReleaseResult{}, err
	}

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return ReleaseResult{}, err
	}

	rt, exists := state.RuntimeFor(s.Provider.Kind(), s.Provider.Target())
	if !exists {
		return ReleaseResult{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"selected runtime is not trusted")
	}

	operation := authority.ReleaseEgress
	if recovering {
		operation = authority.RecoverEgress
	}

	result, err := operation(s.Ctx, reservationID, s.Provider.Transport(), keys, rt)
	if err != nil {
		return ReleaseResult{}, ReservationError(err)
	}

	return ReleaseResult{
		AuthorityID:          authority.Info().ID,
		ReleasedEgressResult: result,
		State:                "released",
	}, nil
}
