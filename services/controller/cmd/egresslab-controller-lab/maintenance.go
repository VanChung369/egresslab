package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

const maintenanceOutputLimit = 1 << 20

var errMaintenanceReceipt = errors.New("the guest command printed no sealed maintenance receipt")

type maintenanceAuthority struct {
	ID              string `json:"id"`
	PublicKeySHA256 string `json:"public_key_sha256"`
}

type maintenanceInput struct {
	RuntimeID    string                      `json:"runtime_id"`
	Reservations []control.EgressReservation `json:"reservations"`
	Authority    maintenanceAuthority        `json:"authority"`
	Maintenance  control.MaintenanceTicket   `json:"maintenance"`
}

type boundedOutput struct {
	data     []byte
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	kept := p
	if room := maintenanceOutputLimit - len(b.data); len(kept) > room {
		kept, b.overflow = kept[:room], true
	}
	b.data = append(b.data, kept...)

	return len(p), nil
}

func (s *session) withRuntimeMaintenance(runtimeID string, command []string) error {
	authority, _, err := s.openReservationAuthority()
	if err != nil {
		return reservationCommandError(err)
	}

	ticket, err := authority.BeginRuntimeMaintenance(runtimeID)
	if err != nil {
		return reservationCommandError(err)
	}

	return s.runMaintenance(authority, ticket, command)
}

func (s *session) resumeRuntimeMaintenance(runtimeID string, command []string) error {
	authority, _, err := s.openReservationAuthority()
	if err != nil {
		return reservationCommandError(err)
	}

	ticket, err := authority.PendingRuntimeMaintenance(runtimeID)
	if err != nil {
		return reservationCommandError(err)
	}

	return s.runMaintenance(authority, ticket, command)
}

func (s *session) maintenanceStatus() error {
	authority, _, err := s.openReservationAuthority()
	if err != nil {
		return reservationCommandError(err)
	}

	pending, err := authority.RuntimeMaintenance()
	if err != nil {
		return reservationCommandError(err)
	}

	return s.print(struct {
		Maintenance *control.MaintenanceTicket `json:"maintenance"`
	}{pending})
}

func (s *session) runMaintenance(authority *control.ReservationAuthority, ticket control.MaintenanceTicket, command []string) error {
	info := authority.Info()

	data, err := json.Marshal(maintenanceInput{
		RuntimeID:    ticket.RuntimeID,
		Reservations: []control.EgressReservation{},
		Authority:    maintenanceAuthority{ID: info.ID, PublicKeySHA256: info.PublicKeySHA256},
		Maintenance:  ticket,
	})
	if err != nil {
		return stillPending(ticket, err)
	}

	output := &boundedOutput{}
	child := exec.Command(command[0], command[1:]...)
	child.Stdin = bytes.NewReader(data)
	child.Stdout = io.MultiWriter(s.d.stdout, output)
	child.Stderr = os.Stderr

	if err := child.Run(); err != nil {
		return stillPending(ticket, err)
	}

	receipt, err := parseMaintenanceReceipt(output)
	if err != nil {
		return stillPending(ticket, err)
	}

	err = authority.FinishRuntimeMaintenance(receipt)
	if err != nil && !errors.Is(err, control.ErrReservationStateUncertain) && !errors.Is(err, control.ErrMaintenanceNotPending) {
		return stillPending(ticket, err)
	}

	return reservationCommandError(err)
}

func stillPending(ticket control.MaintenanceTicket, err error) error {
	return reservationCommandError(errors.Join(fmt.Errorf("%w: %s on %s; run resume-runtime-maintenance %s",
		control.ErrRuntimeMaintenancePending, ticket.ID, ticket.RuntimeID, ticket.RuntimeID), err))
}

// parseMaintenanceReceipt accepts only one JSON object whose maintenance field is the full receipt.
func parseMaintenanceReceipt(output *boundedOutput) (control.MaintenanceReceipt, error) {
	if output.overflow {
		return control.MaintenanceReceipt{}, errMaintenanceReceipt
	}

	if control.RejectRepeatedKeys(output.data) != nil {
		return control.MaintenanceReceipt{}, errMaintenanceReceipt
	}

	var result struct {
		Maintenance json.RawMessage `json:"maintenance"`
	}

	decoder := json.NewDecoder(bytes.NewReader(output.data))
	if err := decoder.Decode(&result); err != nil || len(result.Maintenance) == 0 {
		return control.MaintenanceReceipt{}, errors.Join(errMaintenanceReceipt, err)
	}

	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return control.MaintenanceReceipt{}, errMaintenanceReceipt
	}

	var receipt control.MaintenanceReceipt

	strict := json.NewDecoder(bytes.NewReader(result.Maintenance))
	strict.DisallowUnknownFields()

	if err := strict.Decode(&receipt); err != nil {
		return control.MaintenanceReceipt{}, errors.Join(errMaintenanceReceipt, err)
	}

	return receipt, nil
}
