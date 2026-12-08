//go:build darwin || linux || windows

package control

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRuntimeMaintenancePinsEmptyTargetWhileAllowingReaders(t *testing.T) {
	_, authority, _ := newTestAuthority(t)
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	base := reservationTestBase
	hold, err := reserveDurableEgressJournal(t.Context(), journal,
		testReservationAdmission(t, 1, 1, 1, "8.8.4.4", base), func() time.Time {
			return base.Add(11 * time.Second)
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.WithRuntimeMaintenance(hold.Owner.RuntimeID, func() error {
		t.Fatal("maintenance ran with an active hold on its target")
		return nil
	}); !errors.Is(err, ErrRuntimeReservationsHeld) {
		t.Fatalf("unexpected active hold result: %v", err)
	}
	commandErr := errors.New("command failed")
	if err := authority.WithRuntimeMaintenance("runtime_"+strings.Repeat("f", 32), func() error {
		if items, err := authority.List(); err != nil || len(items) != 1 || items[0].ID != hold.ID {
			t.Fatalf("reader blocked or hold changed: %v", err)
		}
		if writer, err := journal.open(); !errors.Is(err, ErrReservationBusy) {
			if err == nil {
				_ = writer.Close()
			}
			t.Fatalf("writer was not held off: %v", err)
		}
		return commandErr
	}); !errors.Is(err, commandErr) {
		t.Fatalf("lost maintenance command error: %v", err)
	}
	writer, err := journal.open()
	if err != nil {
		t.Fatalf("maintenance leaked the journal lock: %v", err)
	}
	_ = writer.Close()
}
