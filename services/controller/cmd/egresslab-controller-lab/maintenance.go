package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

const maintenanceOutputLimit = 1 << 20

// maintenanceOutputWait is how long the child's pipes may stay open after it exits; a descendant may hold them.
var maintenanceOutputWait = 5 * time.Second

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
	child := maintenanceProcess(command, data, s.d.stdout, output)

	// ErrWaitDelay: the child exited 0 and its pipes were then closed; the receipt captured until then decides.
	if err := child.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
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

// maintenanceProcess gives the child pipes, never this process's own handles. On Windows Go may keep an
// overlapped stdout or stderr on its I/O completion port, and the child's own I/O on it can then crash this process.
func maintenanceProcess(command []string, input []byte, stdout, receipt io.Writer) *exec.Cmd {
	child := exec.Command(command[0], command[1:]...)
	child.Env = secretenv.Inherited()
	child.Stdin = bytes.NewReader(input)
	child.Stdout = io.MultiWriter(stdout, receipt)
	child.Stderr = struct{ io.Writer }{os.Stderr}
	child.WaitDelay = maintenanceOutputWait
	return child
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
