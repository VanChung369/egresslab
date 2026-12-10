//go:build windows || linux || darwin

package control

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// requireTornEverywhere parses every cut of data that ends inside its frame from start to the end,
// and requires corruption with nothing replayed.
func requireTornEverywhere(t *testing.T, data []byte, start int, parse func([]byte) (reservationJournalState, error)) {
	t.Helper()

	for n := start + 1; n < len(data); n++ {
		state, err := parse(data[:n])
		if !errors.Is(err, ErrReservationJournalCorrupt) || state.registry != nil {
			t.Fatalf("cut at byte %d of %d: %v", n, len(data), err)
		}
	}
}

// A cut on a frame boundary is a valid shorter journal: a rollback the chain cannot detect
// (ARCHITECTURE.md, journal recovery). Inside any frame it is corruption.
func TestJournalRejectsEveryTornFrame(t *testing.T) {
	first := testJournalHold(t, 1, 1, 1, "8.8.4.4")
	one := testJournalBytes(t, first)
	two := testJournalBytes(t, first, testJournalHold(t, 2, 2, 2, "8.8.8.8"))

	requireTornEverywhere(t, one, len(reservationJournalMagic), parseReservationJournal)
	requireTornEverywhere(t, two, len(one), parseReservationJournal)

	if state, err := parseReservationJournal(two[:len(one)]); err != nil || len(state.registry.snapshot()) != 1 {
		t.Fatalf("the prefix of whole frames: %v", err)
	}
}

func TestJournalRejectsEveryTornReleaseFrame(t *testing.T) {
	f := newReleaseTestFixture(t)
	held := f.journalBytes(t)

	if _, err := f.release(); err != nil {
		t.Fatal(err)
	}

	released := f.journalBytes(t)
	if len(released) <= len(held) {
		t.Fatal("the release appended no frame")
	}

	requireTornEverywhere(t, released, len(held), f.journal.parse)

	if state, err := f.journal.parse(released); err != nil || len(state.registry.snapshot()) != 0 {
		t.Fatalf("the whole release: %v", err)
	}

	if state, err := f.journal.parse(held); err != nil || len(state.registry.snapshot()) != 1 {
		t.Fatalf("the journal without its release: %v", err)
	}
}

// Nothing repairs or truncates a torn journal: every entry point that reads it refuses, and its
// bytes stay as they were.
func TestNothingRepairsATornJournal(t *testing.T) {
	f := newReleaseTestFixture(t)
	path := filepath.Join(f.dir, reservationJournalFile)

	torn := append(f.journalBytes(t), 0, 0, 1)
	if err := os.WriteFile(path, torn, 0o600); err != nil {
		t.Fatal(err)
	}

	base := reservationTestBase
	other := testRuntimeID(2)

	id, err := newMaintenanceID()
	if err != nil {
		t.Fatal(err)
	}

	// Valid for the authority, so only the journal can refuse it: there is no fence.
	receipt := sealed(MaintenanceTicket{Version: maintenanceVersion, ID: id, RuntimeID: testRuntimeID(3),
		AuthorityID: f.journal.authority.ID, PublicKeySHA256: f.journal.authority.PublicKeySHA256})

	for _, entry := range []struct {
		name string
		want error
		call func() error
	}{
		{"list", ErrReservationJournalCorrupt, func() error { _, err := f.authority.List(); return err }},
		{"reserve", ErrReservationJournalCorrupt, func() error {
			_, err := reserveDurableEgressJournal(context.Background(), f.journal,
				testReservationAdmission(t, 2, 2, 2, "8.8.8.8", base), func() time.Time { return base.Add(11 * time.Second) })
			return err
		}},
		{"release", ErrReservationJournalCorrupt, func() error { _, err := f.release(); return err }},
		{"begin maintenance", ErrReservationJournalCorrupt, func() error { _, err := f.authority.BeginRuntimeMaintenance(other); return err }},
		{"maintenance status", ErrReservationJournalCorrupt, func() error { _, err := f.authority.RuntimeMaintenance(); return err }},
		{"resume maintenance", ErrReservationJournalCorrupt, func() error { _, err := f.authority.PendingRuntimeMaintenance(other); return err }},
		{"finish maintenance", ErrReservationJournalCorrupt, func() error { return f.authority.FinishRuntimeMaintenance(receipt) }},
		{"initialize", ErrReservationAuthorityExists, func() error { _, err := InitializeReservationAuthority(f.dir, f.signer); return err }},
	} {
		if err := entry.call(); !errors.Is(err, entry.want) {
			t.Fatalf("%s on a torn journal: %v", entry.name, err)
		}

		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(torn, after) {
			t.Fatalf("%s changed the torn journal: %v", entry.name, err)
		}
	}
}
