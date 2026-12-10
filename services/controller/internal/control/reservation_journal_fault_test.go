//go:build windows || linux || darwin

package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// faultJournalAppender writes at most writeLimit bytes of a frame (all of it when negative), then
// returns writeErr with the count; it fails its flush with syncErr.
type faultJournalAppender struct {
	*os.File

	writeLimit int
	writeErr   error
	syncErr    error
}

func (f *faultJournalAppender) Write(p []byte) (int, error) {
	if f.writeLimit >= 0 && len(p) > f.writeLimit {
		n, err := f.File.Write(p[:f.writeLimit])
		if err == nil {
			err = f.writeErr
		}
		return n, err
	}

	return f.File.Write(p)
}

func (f *faultJournalAppender) Sync() error {
	if f.syncErr != nil {
		return f.syncErr
	}

	return f.File.Sync()
}

// appendWithFault appends the frame that build makes from the replayed state, through fault, and
// closes the lock before returning (Windows reads a locked range as an error).
func appendWithFault(t *testing.T, journal reservationJournalSpec, fault faultJournalAppender,
	build func(*reservationJournalState) []byte) ([]byte, error) {
	t.Helper()

	handle, err := journal.open()
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()

	state, err := journal.read(handle.File)
	if err != nil {
		t.Fatal(err)
	}

	frame := build(&state)
	fault.File = handle.File

	return frame, appendJournalFrame(&fault, state, frame)
}

func holdFrame(t *testing.T, hold EgressReservation) func(*reservationJournalState) []byte {
	return func(state *reservationJournalState) []byte {
		frame, err := encodeReservationFrame(hold, state.tail)
		if err != nil {
			t.Fatal(err)
		}

		return frame
	}
}

func releaseFrame(t *testing.T, f releaseTestFixture) func(*reservationJournalState) []byte {
	return func(state *reservationJournalState) []byte {
		record := reservationReleaseRecord{Type: reservationReleaseType, Receipt: f.admission.receipt,
			ReleasedAt: f.now.UTC()}

		if err := state.applyRelease(record, f.journal.authority); err != nil {
			t.Fatal(err)
		}

		frame, err := encodeReleaseFrame(record, state.tail)
		if err != nil {
			t.Fatal(err)
		}

		return frame
	}
}

// writeLimits cuts a frame of size n before its first byte, inside its length, payload and digest,
// and before its last byte.
func writeLimits(n int) []int { return []int{0, 1, 4, 4 + (n-4-sha256.Size)/2, n - sha256.Size, n - 1} }

// A failed append is uncertain, never a refusal: no bytes leave the journal as it was, part of a
// frame leaves it corrupt and refused, never truncated, and a complete frame whose flush failed is
// kept, never rolled back.
func TestJournalAppendFaults(t *testing.T) {
	failed := errors.New("injected I/O failure")

	type kind struct {
		name    string
		fixture func(t *testing.T) (reservationJournalSpec, func(*reservationJournalState) []byte, string)
		// committed tells whether the record is in force once its frame is complete.
		committed func(t *testing.T, journal reservationJournalSpec) bool
	}

	holds := func(t *testing.T, journal reservationJournalSpec) int {
		t.Helper()

		state, err := loadReservationJournalState(journal)
		if err != nil {
			t.Fatal(err)
		}

		return len(state.registry.snapshot())
	}

	for _, k := range []kind{
		{
			name: "hold",
			fixture: func(t *testing.T) (reservationJournalSpec, func(*reservationJournalState) []byte, string) {
				dir, authority, _ := newTestAuthority(t)

				journal, err := authority.journal()
				if err != nil {
					t.Fatal(err)
				}

				return journal, holdFrame(t, testJournalHold(t, 1, 1, 1, "8.8.4.4")), dir
			},
			committed: func(t *testing.T, journal reservationJournalSpec) bool { return holds(t, journal) == 1 },
		},
		{
			name: "release",
			fixture: func(t *testing.T) (reservationJournalSpec, func(*reservationJournalState) []byte, string) {
				f := newReleaseTestFixture(t)
				return f.journal, releaseFrame(t, f), f.dir
			},
			committed: func(t *testing.T, journal reservationJournalSpec) bool { return holds(t, journal) == 0 },
		},
	} {
		t.Run(k.name, func(t *testing.T) {
			journal, build, _ := k.fixture(t)

			frame, _ := appendWithFault(t, journal, faultJournalAppender{writeLimit: 0}, build)
			if k.committed(t, journal) {
				t.Fatal("nothing written, yet the record is in force")
			}

			size := len(frame)

			// Both shapes of a short write: a short count alone, and a short count with an error.
			faults := []faultJournalAppender{}
			for _, limit := range writeLimits(size) {
				faults = append(faults, faultJournalAppender{writeLimit: limit},
					faultJournalAppender{writeLimit: limit, writeErr: failed})
			}

			for _, fault := range faults {
				limit := fault.writeLimit
				journal, build, dir := k.fixture(t)
				path := filepath.Join(dir, reservationJournalFile)

				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}

				frame, err := appendWithFault(t, journal, fault, build)
				if !errors.Is(err, ErrReservationStateUncertain) || fault.writeErr != nil && !errors.Is(err, failed) {
					t.Fatalf("%d of %d bytes: %v", limit, size, err)
				}

				// Exactly what was written stays: nothing truncated, nothing completed.
				torn, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(torn, append(before, frame[:limit]...)) {
					t.Fatalf("%d of %d bytes: the journal is not the write's result: %v", limit, size, err)
				}

				if limit == 0 {
					continue
				}

				if _, err := loadReservationJournalState(journal); !errors.Is(err, ErrReservationJournalCorrupt) {
					t.Fatalf("%d of %d bytes: a torn frame replayed: %v", limit, size, err)
				}

				next := testReservationAdmission(t, 9, 9, 9, "9.9.9.9", reservationTestBase)
				if _, err := reserveDurableEgressJournal(context.Background(), journal, next,
					func() time.Time { return reservationTestBase.Add(11 * time.Second) }); !errors.Is(err,
					ErrReservationJournalCorrupt) {
					t.Fatalf("%d of %d bytes: reserved on a torn journal: %v", limit, size, err)
				}

				if after, err := os.ReadFile(path); err != nil || !bytes.Equal(torn, after) {
					t.Fatalf("%d of %d bytes: the torn journal was changed", limit, size)
				}
			}

			journal, build, _ = k.fixture(t)

			_, err := appendWithFault(t, journal, faultJournalAppender{writeLimit: -1, syncErr: failed}, build)
			if !errors.Is(err, ErrReservationStateUncertain) || !errors.Is(err, failed) {
				t.Fatalf("failed flush: %v", err)
			}

			if !k.committed(t, journal) {
				t.Fatal("a complete frame whose flush failed was rolled back")
			}
		})
	}
}

// A release lost before its frame leaves the hold: nothing releases it on its own. One committed
// whose answer was lost is found by inspecting the journal, and a retry finds nothing to release.
func TestJournalReleaseOutcomeIsInTheJournal(t *testing.T) {
	f := newReleaseTestFixture(t)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := releaseDurableEgressJournal(canceled, f.journal, f.admission, f.clock); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled release: %v", err)
	}

	if items, err := f.authority.List(); err != nil || len(items) != 1 || items[0].ID != f.admission.hold.ID {
		t.Fatalf("a release that never reached the journal freed the hold: %v %v", items, err)
	}

	if _, err := f.release(); err != nil {
		t.Fatal(err)
	}

	if items, err := f.authority.List(); err != nil || len(items) != 0 {
		t.Fatalf("committed release not in the journal: %v %v", items, err)
	}

	if _, err := f.release(); !errors.Is(err, ErrReservationNotFound) {
		t.Fatalf("a retried release: %v", err)
	}
}
