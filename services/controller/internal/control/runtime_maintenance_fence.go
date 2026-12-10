package control

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

const (
	maintenanceFenceFile  = "runtime-maintenance.json"
	maintenanceFenceLimit = 8192
	maintenanceVersion    = 1
	maintenanceIDPrefix   = "maintenance_"
	maintenanceIDBytes    = 16
	MaintenanceSealed     = "sealed"
)

var (
	ErrRuntimeMaintenancePending   = errors.New("runtime maintenance is pending")
	ErrMaintenanceIdentityMismatch = errors.New("runtime maintenance identity mismatch")
	ErrMaintenanceNotPending       = errors.New("no runtime maintenance is pending for this runtime")

	maintenanceIDPattern = regexp.MustCompile(`^maintenance_[0-9a-f]{32}$`)
)

type MaintenanceTicket struct {
	Version         int    `json:"version"`
	ID              string `json:"maintenance_id"`
	RuntimeID       string `json:"runtime_id"`
	AuthorityID     string `json:"authority_id"`
	PublicKeySHA256 string `json:"public_key_sha256"`
}

type MaintenanceReceipt struct {
	MaintenanceTicket

	State string `json:"state"`
}

func newMaintenanceID() (string, error) {
	var raw [maintenanceIDBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}

	return maintenanceIDPrefix + hex.EncodeToString(raw[:]), nil
}

func (t MaintenanceTicket) validFor(authority ReservationAuthorityInfo) bool {
	return t.Version == maintenanceVersion && maintenanceIDPattern.MatchString(t.ID) && ValidRuntimeID(t.RuntimeID) &&
		t.AuthorityID == authority.ID && t.PublicKeySHA256 == authority.PublicKeySHA256
}

func pendingMaintenanceError(t MaintenanceTicket) error {
	return fmt.Errorf("%w: %s on %s", ErrRuntimeMaintenancePending, t.ID, t.RuntimeID)
}

// readMaintenanceFence needs the journal lock held.
func readMaintenanceFence(journal reservationJournalSpec) (*MaintenanceTicket, error) {
	if journal.authority == nil {
		return nil, ErrReservationUnavailable
	}

	file, err := openReservationFile(filepath.Join(journal.directory, maintenanceFenceFile), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, errors.Join(ErrMaintenanceIdentityMismatch, err)
	}

	defer file.Close()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.Join(ErrMaintenanceIdentityMismatch, err)
	}

	data, err := io.ReadAll(io.LimitReader(file, maintenanceFenceLimit+1))
	if err != nil {
		return nil, errors.Join(ErrMaintenanceIdentityMismatch, err)
	}

	if len(data) == 0 || len(data) > maintenanceFenceLimit {
		return nil, ErrMaintenanceIdentityMismatch
	}

	var ticket MaintenanceTicket

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&ticket); err != nil {
		return nil, errors.Join(ErrMaintenanceIdentityMismatch, err)
	}

	canonical, err := json.Marshal(ticket)
	if err != nil || !bytes.Equal(data, canonical) || !ticket.validFor(*journal.authority) {
		return nil, ErrMaintenanceIdentityMismatch
	}

	// The call that published it may have failed its directory sync: a fence a crash can still take
	// away is never acted on.
	if err := file.Sync(); err != nil {
		return nil, errors.Join(ErrReservationUnavailable, err)
	}

	if err := syncAuthorityDirectory(journal.directory); err != nil {
		return nil, errors.Join(ErrReservationUnavailable, err)
	}

	return &ticket, nil
}

func refuseMaintainedRuntime(journal reservationJournalSpec, runtimeID string) error {
	fence, err := readMaintenanceFence(journal)
	if err != nil {
		return err
	}

	if fence != nil && fence.RuntimeID == runtimeID {
		return pendingMaintenanceError(*fence)
	}

	return nil
}

// BeginRuntimeMaintenance publishes the fence durably before any guest command may run. There is
// one fence per authority; it has no expiry and only FinishRuntimeMaintenance removes it.
func (a *ReservationAuthority) BeginRuntimeMaintenance(runtimeID string) (MaintenanceTicket, error) {
	if !ValidRuntimeID(runtimeID) {
		return MaintenanceTicket{}, ErrValidation
	}

	journal, err := a.journal()
	if err != nil {
		return MaintenanceTicket{}, err
	}

	handle, err := journal.open()
	if err != nil {
		return MaintenanceTicket{}, err
	}
	defer handle.Close()

	state, err := journal.read(handle.File)
	if err != nil {
		return MaintenanceTicket{}, err
	}

	pending, err := readMaintenanceFence(journal)
	if err != nil {
		return MaintenanceTicket{}, err
	}

	if pending != nil {
		return MaintenanceTicket{}, pendingMaintenanceError(*pending)
	}

	for _, hold := range state.registry.snapshot() {
		if hold.Owner.RuntimeID == runtimeID {
			return MaintenanceTicket{}, ErrRuntimeReservationsHeld
		}
	}

	id, err := newMaintenanceID()
	if err != nil {
		return MaintenanceTicket{}, errors.Join(ErrReservationUnavailable, err)
	}

	ticket := MaintenanceTicket{
		Version:         maintenanceVersion,
		ID:              id,
		RuntimeID:       runtimeID,
		AuthorityID:     journal.authority.ID,
		PublicKeySHA256: journal.authority.PublicKeySHA256,
	}

	data, err := json.Marshal(ticket)
	if err != nil {
		return MaintenanceTicket{}, err
	}

	if err := publishReservationFile(journal.directory, maintenanceFenceFile, data); err != nil {
		return MaintenanceTicket{}, err
	}

	return ticket, nil
}

// RuntimeMaintenance reads the pending fence, if any, and changes nothing.
func (a *ReservationAuthority) RuntimeMaintenance() (*MaintenanceTicket, error) {
	journal, err := a.journal()
	if err != nil {
		return nil, err
	}

	handle, err := journal.lock(true)
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	if _, err := journal.read(handle.File); err != nil {
		return nil, err
	}

	return readMaintenanceFence(journal)
}

// PendingRuntimeMaintenance returns the fence a resume must finish: it must name runtimeID, and the
// journal must still hold nothing for that runtime.
func (a *ReservationAuthority) PendingRuntimeMaintenance(runtimeID string) (MaintenanceTicket, error) {
	if !ValidRuntimeID(runtimeID) {
		return MaintenanceTicket{}, ErrValidation
	}

	journal, err := a.journal()
	if err != nil {
		return MaintenanceTicket{}, err
	}

	handle, err := journal.lock(true)
	if err != nil {
		return MaintenanceTicket{}, err
	}
	defer handle.Close()

	state, err := journal.read(handle.File)
	if err != nil {
		return MaintenanceTicket{}, err
	}

	fence, err := readMaintenanceFence(journal)
	if err != nil {
		return MaintenanceTicket{}, err
	}

	if fence == nil {
		return MaintenanceTicket{}, ErrMaintenanceNotPending
	}

	if fence.RuntimeID != runtimeID {
		return MaintenanceTicket{}, errors.Join(ErrMaintenanceNotPending, pendingMaintenanceError(*fence))
	}

	for _, hold := range state.registry.snapshot() {
		if hold.Owner.RuntimeID == runtimeID {
			return MaintenanceTicket{}, ErrRuntimeReservationsHeld
		}
	}

	return *fence, nil
}

// FinishRuntimeMaintenance removes the fence only for the guest's sealed receipt of that same fence.
func (a *ReservationAuthority) FinishRuntimeMaintenance(receipt MaintenanceReceipt) error {
	journal, err := a.journal()
	if err != nil {
		return err
	}

	if receipt.State != MaintenanceSealed || !receipt.validFor(*journal.authority) {
		return ErrMaintenanceIdentityMismatch
	}

	handle, err := journal.open()
	if err != nil {
		return err
	}
	defer handle.Close()

	if _, err := journal.read(handle.File); err != nil {
		return err
	}

	fence, err := readMaintenanceFence(journal)
	if err != nil {
		return err
	}

	if fence == nil {
		return ErrMaintenanceNotPending
	}

	if *fence != receipt.MaintenanceTicket {
		return ErrMaintenanceIdentityMismatch
	}

	if err := os.Remove(filepath.Join(journal.directory, maintenanceFenceFile)); err != nil {
		return errors.Join(ErrReservationUnavailable, err)
	}

	if err := syncReservationDirectory(journal.directory); err != nil {
		return errors.Join(ErrReservationStateUncertain, err)
	}

	return nil
}
