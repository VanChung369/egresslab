package helperipc

import (
	"context"
	"errors"
	"testing"
)

func TestMultiProfileRegistryAdmission(t *testing.T) {
	r := &profileTunnelRegistry{maxSlots: 2}

	a, err := r.claimLocked(snapshotLabA)
	if err != nil {
		t.Fatal(err)
	}

	oldSnapshot := r.published.Load()

	if _, err := r.claimLocked(snapshotLabA); !errors.Is(err, errTunnelSlotBusy) {
		t.Fatalf("a second attempt of one profile: %v", err)
	}

	duplicate := snapshotLabB
	duplicate.Namespace = snapshotLabA.Namespace

	if _, err := r.claimLocked(duplicate); !errors.Is(err, errLabUncertain) {
		t.Fatalf("another profile in A's namespace: %v", err)
	}

	b, err := r.claimLocked(snapshotLabB)
	if err != nil {
		t.Fatal(err)
	}

	if a == b || r.lookupPublished(snapshotLabA.ProfileID) != a || r.lookupPublished(snapshotLabB.ProfileID) != b {
		t.Fatal("incorrect profile ownership")
	}

	if len(oldSnapshot.byProfile) != 1 {
		t.Fatal("a previous snapshot was modified")
	}

	if err := r.validateLocked(); err != nil {
		t.Fatal(err)
	}

	third := LabInfo{ProfileID: "profile_00000000000000ee", Namespace: "egresslab-lab-0000000000000003", State: LabSealed}

	if _, err := r.claimLocked(third); !errors.Is(err, errTunnelSlotBusy) {
		t.Fatalf("capacity exceeded: %v", err)
	}

	if err := r.retireLocked(snapshotLabA, a); err != nil {
		t.Fatal(err)
	}

	if r.lookupPublished(snapshotLabA.ProfileID) != nil || r.lookupPublished(snapshotLabB.ProfileID) != b {
		t.Fatal("retiring A affected B")
	}

	if _, err := r.claimLocked(third); err != nil {
		t.Fatalf("retired capacity not reusable: %v", err)
	}
}

func TestMultiProfileRegistryDefaultLimit(t *testing.T) {
	var r profileTunnelRegistry

	if _, err := r.claimLocked(snapshotLabA); err != nil {
		t.Fatal(err)
	}

	if _, err := r.claimLocked(snapshotLabB); !errors.Is(err, errTunnelSlotBusy) {
		t.Fatalf("default admission changed: %v", err)
	}
}

func TestMultiProfileRegistryRejectsInvalidMembership(t *testing.T) {
	stateA := &profileTunnelState{tunnelProfile: snapshotLabA.ProfileID, namespace: snapshotLabA.Namespace}
	stateB := &profileTunnelState{tunnelProfile: snapshotLabB.ProfileID, namespace: snapshotLabB.Namespace}

	for name, tt := range map[string]struct {
		states map[string]*profileTunnelState
		limit  int
	}{
		"over the limit":     {map[string]*profileTunnelState{snapshotLabA.ProfileID: stateA, snapshotLabB.ProfileID: stateB}, 1},
		"limit zero":         {map[string]*profileTunnelState{}, 0},
		"limit over the cap": {map[string]*profileTunnelState{}, maxManagedLabs + 1},
		"shared namespace": {map[string]*profileTunnelState{snapshotLabA.ProfileID: stateA,
			snapshotLabB.ProfileID: {tunnelProfile: snapshotLabB.ProfileID, namespace: snapshotLabA.Namespace}}, 2},
		"wrong owner": {map[string]*profileTunnelState{snapshotLabB.ProfileID: stateA}, 2},
		"no namespace": {map[string]*profileTunnelState{snapshotLabA.ProfileID: {tunnelProfile: snapshotLabA.ProfileID}},
			2},
		"nil state": {map[string]*profileTunnelState{snapshotLabA.ProfileID: nil}, 2},
	} {
		if err := validateTunnelMembership(tt.states, tt.limit); !errors.Is(err, errLabUncertain) {
			t.Errorf("%s: %v", name, err)
		}
	}

	valid := map[string]*profileTunnelState{snapshotLabA.ProfileID: stateA, snapshotLabB.ProfileID: stateB}
	if err := validateTunnelMembership(valid, 2); err != nil {
		t.Fatal(err)
	}

	if err := (&profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{}}).validate(2); !errors.Is(err,
		errLabUncertain) {
		t.Fatalf("an empty published copy: %v", err)
	}

	if err := (*profileTunnelSnapshot)(nil).validate(2); err != nil {
		t.Fatalf("no published copy: %v", err)
	}
}

func TestMultiProfileReservationRouting(t *testing.T) {
	f, a, b := newTwoPreparedProfiles(t)

	for _, lease := range []isolationLease{a, b} {
		state, record, err := f.labs.resolveTrafficWindowState(lease.info.ReservationID)
		if err != nil || state != lease.state || record == nil || record.candidate != lease.info.CandidateInfo ||
			record.preparationNonce != lease.info.PreparationNonce {
			t.Fatalf("wrong reservation routing: %v", err)
		}
	}

	if _, _, err := f.labs.resolveTrafficWindowState("reservation_000000000000000000000000000000ee"); !errors.Is(err,
		errLabAuthorization) {
		t.Fatalf("unknown reservation: %v", err)
	}

	f.labs.retirementMu.Lock()
	f.labs.candidateRetirements[b.info.ReservationNonce].reservationID = a.info.ReservationID
	f.labs.retirementMu.Unlock()

	if _, _, err := f.labs.resolveTrafficWindowState(a.info.ReservationID); !errors.Is(err, errLabUncertain) {
		t.Fatalf("an ambiguous reservation was selected: %v", err)
	}
}

// The exported window, routed by its reservation's record, opens only while that record still
// describes exactly the lease. One profile: the fake backend has one generation for every tunnel.
func TestPreparedWindowRechecksItsRecord(t *testing.T) {
	f, windows, preparation, lease := newTrafficWindowFixture(t)
	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

	run := func(context.Context) error { return nil }

	if err := f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, run); err != nil ||
		windows.opened != 1 {
		t.Fatalf("routed window: %v", err)
	}

	f.labs.retirementMu.Lock()
	f.labs.candidateRetirements[preparation.Intent.ReservationNonce].authorityID = "authority_ffffffffffffffffffffffffffffffff"
	f.labs.retirementMu.Unlock()

	if err := f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, run); !errors.Is(err,
		errLabAuthorization) || windows.opened != 1 || state.preparedLease == nil {
		t.Fatalf("a window opened on a record that no longer describes its lease: %v", err)
	}
}
