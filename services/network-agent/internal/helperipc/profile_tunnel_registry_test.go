package helperipc

import (
	"errors"
	"testing"
)

func TestProfileTunnelRegistryLifecycle(t *testing.T) {
	f := newTunnelFixture(t)
	other := f.createLab(t, tunnelTestProfile)
	r := &f.labs.tunnelStates

	if len(r.byProfile) != 0 || r.active.Load() != nil {
		t.Fatal("registry must start empty")
	}

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	stateA, ok := r.getLocked(f.lab.ProfileID)
	if !ok || stateA.namespace != f.lab.Namespace || r.active.Load() != stateA {
		t.Fatal("A's attempt not registered")
	}

	// Survives A's disconnect (it is another profile's), so B could only get it by reusing A's state.
	stateA.localCandidate = &localEgressCandidate{}
	stateA.localCandidate.info.ProfileID = other.ProfileID

	// Still one tunnel at a time.
	if _, err := f.execute(f.connectRequestFor(other)); !errors.Is(err, errTunnelSlotBusy) || len(r.byProfile) != 1 {
		t.Fatalf("second tunnel: %v", err)
	}

	if _, err := f.execute(existingLabRequest(OpDisconnect, f.lab)); err != nil {
		t.Fatal(err)
	}

	if len(r.byProfile) != 0 || r.active.Load() != nil {
		t.Fatal("confirmed cleanup did not retire A")
	}

	if _, err := f.execute(f.connectRequestFor(other)); err != nil {
		t.Fatal(err)
	}

	stateB, ok := r.getLocked(other.ProfileID)
	if !ok || r.active.Load() != stateB || stateB.namespace != other.Namespace {
		t.Fatal("B's attempt not registered or not active")
	}

	if stateB == stateA || stateB.verifiedEvidence != nil || stateB.localCandidate != nil ||
		stateB.preparedLease != nil || stateB.candidateGeneration != "" {
		t.Fatal("B reused A's state")
	}
}

func TestProfileTunnelRegistryStageRefusal(t *testing.T) {
	f := newTunnelFixture(t)
	f.tunnels.connectErr = ErrStageNotFound

	if _, err := f.execute(f.connectRequest()); !errors.Is(err, ErrStageNotFound) {
		t.Fatalf("unexpected refusal: %v", err)
	}

	r := &f.labs.tunnelStates
	if lab, _ := f.labs.labs.get(f.lab.ProfileID); len(r.byProfile) != 0 || r.active.Load() != nil || lab.State != LabSealed {
		t.Fatal("a refused stage left an attempt behind")
	}

	f.tunnels.connectErr = nil

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}
}

func TestProfileTunnelRegistryKeepsFailedCleanup(t *testing.T) {
	f := newTunnelFixture(t)
	other := f.createLab(t, tunnelTestProfile)

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	r := &f.labs.tunnelStates
	state := r.active.Load()
	f.tunnels.cleanupErr = errors.New("cleanup failed")

	if _, err := f.execute(existingLabRequest(OpDisconnect, f.lab)); !errors.Is(err, errLabUncertain) {
		t.Fatalf("failed cleanup: %v", err)
	}

	if r.active.Load() != state || r.byProfile[f.lab.ProfileID] != state {
		t.Fatal("an uncertain cleanup lost its state")
	}

	if _, err := f.execute(f.connectRequestFor(other)); !errors.Is(err, errTunnelSlotBusy) {
		t.Fatalf("second attempt beside an uncertain one: %v", err)
	}

	f.tunnels.cleanupErr = nil

	if _, err := f.execute(existingLabRequest(OpDisconnect, f.lab)); err != nil {
		t.Fatal(err)
	}

	if len(r.byProfile) != 0 || r.active.Load() != nil {
		t.Fatal("a confirmed retry did not retire the state")
	}
}
