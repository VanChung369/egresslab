package main

import (
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type (
	reservationListResult           = labops.ReservationListResult
	reservationCommandResult        = labops.ReserveResult
	reservationReleaseCommandResult = labops.ReleaseResult
)

const (
	codeReservationBusy              = labops.CodeReservationBusy
	codeReservationUnavailable       = labops.CodeReservationUnavailable
	codeReservationAuthorityExists   = labops.CodeReservationAuthorityExists
	codeReservationAuthorityMismatch = labops.CodeReservationAuthorityMismatch
	codeReservationJournalCorrupt    = labops.CodeReservationJournalCorrupt
	codeReservationCollision         = labops.CodeReservationCollision
	codeReservationHeld              = labops.CodeReservationHeld
	codeReservationLimit             = labops.CodeReservationLimit
	codeReservationExpired           = labops.CodeReservationExpired
	codeReservationInvalid           = labops.CodeReservationInvalid
	codeLeasePreparationUnconfirmed  = labops.CodeLeasePreparationUnconfirmed

	codeReservationNotFound           = labops.CodeReservationNotFound
	codeReservationOwnerRetired       = labops.CodeReservationOwnerRetired
	codeReservationReleaseInvalid     = labops.CodeReservationReleaseInvalid
	codeLeaseRevocationUnconfirmed    = labops.CodeLeaseRevocationUnconfirmed
	codeReservationReleaseUnconfirmed = labops.CodeReservationReleaseUnconfirmed
)

func reservationCommandError(err error) error { return labops.ReservationError(err) }

func (s *session) openReservationAuthority() (*control.ReservationAuthority, keystore.KeyStore, error) {
	return s.ops().OpenReservationAuthority()
}

func (s *session) initReservations() error {
	info, err := s.ops().InitReservations()
	if err != nil {
		return err
	}

	return s.print(struct {
		Authority    control.ReservationAuthorityInfo `json:"authority"`
		NetworkReady bool                             `json:"network_ready"`
	}{Authority: info})
}

func (s *session) listReservations() error {
	result, err := s.ops().ListReservations()
	if err != nil {
		return err
	}

	return s.print(result)
}

func (s *session) reserveEgress(profileID, namespace string, retryEvidence, prepareRoute bool) (reservationCommandResult, error) {
	ops := s.ops()
	reserve := ops.ReserveProfileEgress
	if prepareRoute {
		reserve = ops.ReserveMonitoredRouteEgress
	}
	timings := labops.DefaultRecoveryTimings()
	for attempt := 1; ; attempt++ {
		result, err := reserve(profileID, namespace)
		// Only this pre-commit refusal is safe to retry. An unconfirmed preparation can have a hold.
		if !retryEvidence || labruntime.ErrorCode(err) != labruntime.CodeEvidenceUnavailable || attempt >= timings.Probes {
			return result, err
		}
		select {
		case <-s.ctx.Done():
			return reservationCommandResult{}, s.ctx.Err()
		case <-time.After(timings.ProbeGap):
		}
	}
}

func (s *session) releaseEgress(reservationID string, recovering bool) (reservationReleaseCommandResult, error) {
	if recovering {
		return s.ops().RecoverEgress(reservationID)
	}

	return s.ops().ReleaseEgress(reservationID)
}
