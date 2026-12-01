package helperipc

import (
	"errors"
	"testing"
)

// Without publishing.
func (r *profileTunnelRegistry) setForTest(profileID string, state *profileTunnelState) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.byProfile == nil {
		r.byProfile = make(map[string]*profileTunnelState)
	}

	r.byProfile[profileID] = state
}

func (r *profileTunnelRegistry) dropForTest(profileID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.byProfile, profileID)
}

// single returns the one published state, or nil for anything else.
func (s *profileTunnelSnapshot) single() *profileTunnelState {
	if s == nil || len(s.byProfile) != 1 {
		return nil
	}

	for profileID, state := range s.byProfile {
		if profileID != "" && state != nil && state.tunnelProfile == profileID {
			return state
		}
	}

	return nil
}

func (r *profileTunnelRegistry) publishedSingle() *profileTunnelState {
	return r.published.Load().single()
}

// current is for tests only, so that production cannot use it: the one published state, or a
// detached empty one that is never registered. Tests must not write through it with no attempt.
func (r *profileTunnelRegistry) current() *profileTunnelState {
	if state := r.publishedSingle(); state != nil {
		return state
	}

	return &profileTunnelState{}
}

func TestProfileTunnelRegistryLifecycle(t *testing.T) {
	f := newTunnelFixture(t)
	other := f.createLab(t, tunnelTestProfile)
	r := &f.labs.tunnelStates

	if len(r.byProfile) != 0 || r.published.Load() != nil {
		t.Fatal("registry must start empty")
	}

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	stateA, ok := r.getLocked(f.lab.ProfileID)
	if !ok || stateA.namespace != f.lab.Namespace || r.lookupPublished(f.lab.ProfileID) != stateA {
		t.Fatal("A's attempt not registered")
	}

	// Still one tunnel at a time.
	if _, err := f.execute(f.connectRequestFor(other)); !errors.Is(err, errTunnelSlotBusy) || len(r.byProfile) != 1 {
		t.Fatalf("second tunnel: %v", err)
	}

	if _, err := f.execute(existingLabRequest(OpDisconnect, f.lab)); err != nil {
		t.Fatal(err)
	}

	if len(r.byProfile) != 0 || r.published.Load() != nil {
		t.Fatal("confirmed cleanup did not retire A")
	}

	if _, err := f.execute(f.connectRequestFor(other)); err != nil {
		t.Fatal(err)
	}

	stateB, ok := r.getLocked(other.ProfileID)
	if !ok || r.lookupPublished(other.ProfileID) != stateB || r.lookupPublished(f.lab.ProfileID) != nil || stateB.namespace != other.Namespace {
		t.Fatal("B's attempt not registered or not published alone")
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
	if lab, _ := f.labs.labs.get(f.lab.ProfileID); len(r.byProfile) != 0 || r.published.Load() != nil || lab.State != LabSealed {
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
	state := r.publishedSingle()
	f.tunnels.cleanupErr = errors.New("cleanup failed")

	if _, err := f.execute(existingLabRequest(OpDisconnect, f.lab)); !errors.Is(err, errLabUncertain) {
		t.Fatalf("failed cleanup: %v", err)
	}

	if r.lookupPublished(f.lab.ProfileID) != state || r.byProfile[f.lab.ProfileID] != state {
		t.Fatal("an uncertain cleanup lost its state")
	}

	if _, err := f.execute(f.connectRequestFor(other)); !errors.Is(err, errTunnelSlotBusy) {
		t.Fatalf("second attempt beside an uncertain one: %v", err)
	}

	f.tunnels.cleanupErr = nil

	if _, err := f.execute(existingLabRequest(OpDisconnect, f.lab)); err != nil {
		t.Fatal(err)
	}

	if len(r.byProfile) != 0 || r.published.Load() != nil {
		t.Fatal("a confirmed retry did not retire the state")
	}
}
