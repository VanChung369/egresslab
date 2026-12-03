package main

import (
	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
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

func (s *session) reserveEgress(profileID, namespace string) (reservationCommandResult, error) {
	return s.ops().ReserveEgress(profileID, namespace)
}

func (s *session) releaseEgress(reservationID string, recovering bool) (reservationReleaseCommandResult, error) {
	if recovering {
		return s.ops().RecoverEgress(reservationID)
	}

	return s.ops().ReleaseEgress(reservationID)
}
