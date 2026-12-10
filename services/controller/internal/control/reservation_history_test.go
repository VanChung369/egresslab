//go:build windows || linux || darwin

package control

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A release keeps its reservation's ID and owner through a replay: a new owner may take the
// address, never the ID or the owner, not even through a frame written by hand.
func TestReleasedHistorySurvivesReplay(t *testing.T) {
	f := newReleaseTestFixture(t)
	old := f.admission.hold

	if _, err := f.release(); err != nil {
		t.Fatal(err)
	}

	state, err := loadReservationJournalState(f.journal)
	if err != nil || len(state.registry.snapshot()) != 0 {
		t.Fatalf("replay after the release: %v", err)
	}

	_, idKept := state.seenIDs[old.ID]
	_, ownerKept := state.seenOwners[old.Owner]

	if !idKept || !ownerKept {
		t.Fatal("the replay lost the released reservation's history")
	}

	if err := state.checkNewHold(old); !errors.Is(err, ErrReservationOwnerRetired) {
		t.Fatalf("retired owner: %v", err)
	}

	reused := testJournalHold(t, 2, 2, 2, "8.8.8.8")
	reused.ID = old.ID

	if err := state.checkNewHold(reused); !errors.Is(err, ErrReservationUnavailable) {
		t.Fatalf("historical ID: %v", err)
	}

	revived := testJournalHold(t, 1, 1, 1, old.IPv4.String())
	if revived.Owner != old.Owner || revived.ID == old.ID {
		t.Fatal("the fixture did not make the retired owner with a fresh ID")
	}

	for name, hold := range map[string]EgressReservation{"released ID": reused, "retired owner": revived} {
		frame, err := encodeReservationFrame(hold, state.tail)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := f.journal.parse(append(f.journalBytes(t), frame...)); !errors.Is(err, ErrReservationJournalCorrupt) {
			t.Fatalf("a frame reusing a %s replayed: %v", name, err)
		}
	}

	now := reservationTestBase.Add(3 * time.Minute)
	next := testReservationAdmission(t, 2, 2, 2, old.IPv4.String(), now.Add(-11*time.Second))

	if _, err := reserveDurableEgressJournal(context.Background(), f.journal, next,
		func() time.Time { return now }); err != nil {
		t.Fatalf("a new owner of the released address: %v", err)
	}
}
