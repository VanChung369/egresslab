//go:build windows || linux || darwin

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

const maintenanceMarkerEnv = "EGRESSLAB_TEST_MAINTENANCE_MARKER"

type maintenanceSnapshot struct {
	RuntimeID string `json:"runtime_id"`
	Authority struct {
		ID              string `json:"id"`
		PublicKeySHA256 string `json:"public_key_sha256"`
	} `json:"authority"`
	Reservations []json.RawMessage `json:"reservations"`
}

func TestMaintenanceChild(t *testing.T) {
	marker := os.Getenv(maintenanceMarkerEnv)
	if marker == "" {
		return
	}

	var snapshot maintenanceSnapshot
	if err := json.NewDecoder(os.Stdin).Decode(&snapshot); err != nil {
		t.Fatal(err)
	}

	if !control.ValidRuntimeID(snapshot.RuntimeID) || snapshot.Authority.ID == "" ||
		snapshot.Authority.PublicKeySHA256 == "" || snapshot.Reservations == nil || len(snapshot.Reservations) != 0 {
		t.Fatal("invalid maintenance snapshot")
	}

	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(marker, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMaintenanceRefusesDurableHold(t *testing.T) {
	h, _, reservationID := setupReleaseCLI(t)

	before := reservationList(t, h)
	if len(before.Reservations) != 1 {
		t.Fatal("expected a durable reservation")
	}

	runtimeID := before.Reservations[0].Owner.RuntimeID
	marker := filepath.Join(t.TempDir(), "maintenance-ran.json")
	t.Setenv(maintenanceMarkerEnv, marker)

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	command := []string{"-approve", "with-runtime-maintenance", runtimeID, executable, "-test.run=^TestMaintenanceChild$"}

	if err := h.run(command...); !errors.Is(err, control.ErrRuntimeReservationsHeld) {
		t.Fatalf("maintenance with a hold: %v", err)
	}

	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the maintenance child ran under a hold")
	}

	if after := reservationList(t, h); !reflect.DeepEqual(before, after) {
		t.Fatal("refused maintenance changed the reservations")
	}

	h.mustRun(releaseCommand("Ubuntu-A", reservationID)...)

	if listed := reservationList(t, h); len(listed.Reservations) != 0 {
		t.Fatal("the reservation was not released")
	}

	h.mustRun(command...)

	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}

	var snapshot maintenanceSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}

	if snapshot.RuntimeID != runtimeID || snapshot.Authority.ID != before.Authority.ID ||
		snapshot.Authority.PublicKeySHA256 != before.Authority.PublicKeySHA256 {
		t.Fatal("the maintenance snapshot changed identity")
	}
}
