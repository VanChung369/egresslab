//go:build windows || linux || darwin

package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Any one of the marker, the journal and a fence left behind is a provisioned authority: it is
// never taken for a first run, and never initialized over.
func TestAnyAuthorityFileLeftIsProvisioned(t *testing.T) {
	empty := t.TempDir()
	if absent, err := ReservationAuthorityAbsent(empty); err != nil || !absent {
		t.Fatalf("an empty directory: %t %v", absent, err)
	}

	for _, tc := range []struct {
		name   string
		remove []string
	}{
		{"marker only", []string{reservationJournalFile, maintenanceFenceFile}},
		{"journal only", []string{reservationAuthorityFile, maintenanceFenceFile}},
		{"fence only", []string{reservationAuthorityFile, reservationJournalFile}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, authority, signer := newTestAuthority(t)

			if _, err := authority.BeginRuntimeMaintenance(testRuntimeID(1)); err != nil {
				t.Fatal(err)
			}

			// Simulated loss, in a test directory only.
			for _, name := range tc.remove {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}

			if absent, err := ReservationAuthorityAbsent(dir); err != nil || absent {
				t.Fatalf("taken for a first run: %t %v", absent, err)
			}

			if _, err := InitializeReservationAuthority(dir, signer); !errors.Is(err, ErrReservationAuthorityExists) {
				t.Fatalf("initialized over what was left: %v", err)
			}
		})
	}

	t.Run("fence as a dangling link", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, maintenanceFenceFile)); err != nil {
			if runtime.GOOS == "windows" {
				t.Skip(err)
			}
			t.Fatal(err)
		}

		if absent, err := ReservationAuthorityAbsent(dir); err != nil || absent {
			t.Fatalf("taken for a first run: %t %v", absent, err)
		}

		if _, err := InitializeReservationAuthority(dir, newSeedSigner()); !errors.Is(err, ErrReservationAuthorityExists) {
			t.Fatalf("initialized over a dangling fence: %v", err)
		}
	})
}

// A fence is flushed, name included, after it is read and before resume, status, reserve or finish
// acts on it: the publication that linked it may have failed its own directory sync. When that sync
// fails they all refuse, and the fence stays.
func TestAFenceIsFlushedBeforeItIsUsed(t *testing.T) {
	_, authority, _ := newTestAuthority(t)

	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}

	injected := errors.New("injected sync failure")
	synced := []string{}
	failFence := false

	previous := syncAuthorityDirectory
	t.Cleanup(func() { syncAuthorityDirectory = previous })

	// Call one is the marker check that takes the lock; call two, the fence read.
	syncAuthorityDirectory = func(dir string) error {
		synced = append(synced, dir)
		if failFence && len(synced) == 2 {
			return injected
		}
		return previous(dir)
	}

	resume := func() (MaintenanceTicket, error) {
		synced = synced[:0]
		return authority.PendingRuntimeMaintenance(testRuntimeID(1))
	}

	if _, err := resume(); !errors.Is(err, ErrMaintenanceNotPending) || len(synced) != 1 {
		t.Fatalf("resume without a fence: %v, synced %v", err, synced)
	}

	ticket, err := authority.BeginRuntimeMaintenance(testRuntimeID(1))
	if err != nil {
		t.Fatal(err)
	}

	failFence = true

	refused := func(name string, err error) {
		t.Helper()

		if !errors.Is(err, ErrReservationUnavailable) || !errors.Is(err, injected) {
			t.Fatalf("%s with the fence unflushed: %v", name, err)
		}
	}

	_, err = resume()
	refused("resume", err)

	synced = synced[:0]
	_, err = authority.RuntimeMaintenance()
	refused("status", err)

	base := reservationTestBase
	synced = synced[:0]
	_, err = reserveDurableEgressJournal(context.Background(), journal,
		testReservationAdmission(t, 2, 2, 2, "8.8.4.4", base), func() time.Time { return base.Add(11 * time.Second) })
	refused("reserve", err)

	synced = synced[:0]
	refused("finish", authority.FinishRuntimeMaintenance(sealed(ticket)))

	if _, err := os.Lstat(fencePath(journal)); err != nil {
		t.Fatalf("the fence is gone: %v", err)
	}

	failFence = false

	if pending, err := resume(); err != nil || pending != ticket {
		t.Fatalf("resume after the sync: %+v %v", pending, err)
	}

	if len(synced) != 2 || synced[1] != journal.directory {
		t.Fatalf("synced %v, want the lock's sync and the fence's", synced)
	}
}
