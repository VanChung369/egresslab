package helperipc

import (
	"context"
	"errors"
	"testing"
)

// A state whose namespace no longer matches its lab authorizes nothing, and the refusals consume no
// capability.
func TestProfileAwareProbeRefusesNamespaceMismatch(t *testing.T) {
	f, backend, reserve := newVerifiedCandidateFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	if state == nil {
		t.Fatal("missing tunnel state")
	}

	namespace, evidence, calls := state.namespace, state.verifiedEvidence, backend.calls
	state.namespace = namespace + "-wrong"

	target := generationTargetIntent(f.lab)
	if _, err := f.labs.readMultiProbeTarget(context.Background(), &target, f.verifier, multiProbeTestRuntimeID); !errors.Is(err, errLabUncertain) {
		t.Fatalf("target: %v", err)
	}

	probe := f.mint(generationProbeIntent(t, f.lab, backend.pin.String(), backend.generation))
	if _, err := f.labs.executeMultiProbe(context.Background(), probe, f.verifier); !errors.Is(err, errLabUncertain) {
		t.Fatalf("probe: %v", err)
	}

	if _, err := runCandidateRequest(f, reserve); !errors.Is(err, errLabUncertain) {
		t.Fatalf("candidate: %v", err)
	}

	if state.verifiedEvidence != evidence || backend.calls != calls {
		t.Fatal("a refused request changed the authorization")
	}

	state.namespace = namespace

	if _, err := runCandidateRequest(f, reserve); err != nil {
		t.Fatalf("the refusal consumed the candidate capability: %v", err)
	}

	if _, err := f.labs.executeMultiProbe(context.Background(), probe, f.verifier); err != nil {
		t.Fatalf("the refusal consumed the probe capability: %v", err)
	}
}

// The lookup goes by profile: the active state alone, without its registry entry, authorizes nothing.
func TestProfileAwareLookupNeedsTheRegistryEntry(t *testing.T) {
	f, _, reserve := newVerifiedCandidateFixture(t)
	r := &f.labs.tunnelStates

	state := r.byProfile[f.lab.ProfileID]
	delete(r.byProfile, f.lab.ProfileID)

	if _, err := runCandidateRequest(f, reserve); !errors.Is(err, errLabUncertain) {
		t.Fatalf("candidate without a registry entry: %v", err)
	}

	r.byProfile[f.lab.ProfileID] = state

	if _, err := runCandidateRequest(f, reserve); err != nil {
		t.Fatalf("the refusal consumed the capability: %v", err)
	}
}

// A faulted lab's unreadable generation is tolerated by a revocation, but not a wrong owner: the
// capability must survive that refusal.
func TestProfileAwareRevocationRefusesWrongOwner(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	lab := f.labs.labs.peek(f.lab.ProfileID)
	lab.State = LabFaulted
	f.labs.labs.set(lab.ProfileID, lab)

	state := f.labs.tunnelStates.publishedSingle()
	state.namespace += "-wrong"

	req := revokeRequest(t, f, preparation)
	cleanups := backend.cleanups

	if _, err := runRevokeLease(f, req); labCode(err) != CodeStateUncertain || backend.cleanups != cleanups {
		t.Fatalf("revocation by a wrong owner: %v", err)
	}

	if record := f.labs.candidateRetirements[req.Intent.ReservationNonce]; record == nil || record.retired {
		t.Fatal("a refused revocation retired the record")
	}

	state.namespace = f.lab.Namespace

	if result, err := runRevokeLease(f, req); err != nil || !result.GenerationRetired {
		t.Fatalf("the refusal consumed the capability: %v", err)
	}
}

func TestProfileAwarePreparationRefusesNamespaceMismatch(t *testing.T) {
	f, _, req := newPreparedLeaseFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	if state == nil {
		t.Fatal("missing tunnel state")
	}

	namespace, candidate := state.namespace, state.localCandidate
	state.namespace = namespace + "-wrong"

	if _, err := runPrepareLease(f, req); !errors.Is(err, errLabUncertain) {
		t.Fatalf("preparation: %v", err)
	}

	if state.localCandidate != candidate || state.preparedLease != nil {
		t.Fatal("a refused preparation changed the candidate or lease")
	}

	state.namespace = namespace

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatalf("the refusal consumed the capability: %v", err)
	}
}

func TestProfileAwareGenerationReadRefusesWrongOwner(t *testing.T) {
	f, backend, _ := newPreparedLeaseFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	if state == nil || state.candidateGeneration == "" {
		t.Fatal("missing tunnel state or candidate generation")
	}

	backend.generation = ipcGenerationB
	state.namespace += "-wrong"

	f.labs.mu.Lock()
	_, err := f.labs.currentGenerationLocked(f.lab)
	f.labs.mu.Unlock()

	if !errors.Is(err, errLabUncertain) || state.candidateGenerationContradicted {
		t.Fatalf("a wrong owner's read: %v, contradicted %v", err, state.candidateGenerationContradicted)
	}
}

func TestProfileAwareSingleSourceProbeRefusesNamespaceMismatch(t *testing.T) {
	f, backend := newProbeFixture(t)
	state := f.labs.tunnelStates.publishedSingle()
	req := f.mint(probeIntent(f.lab))

	state.namespace += "-wrong"

	if _, err := f.labs.executeProbe(context.Background(), req, f.verifier); !errors.Is(err, errLabUncertain) || backend.probeCalls != 0 {
		t.Fatalf("probe: %v, %d calls", err, backend.probeCalls)
	}

	state.namespace = f.lab.Namespace

	if _, err := f.labs.executeProbe(context.Background(), req, f.verifier); err != nil {
		t.Fatalf("the refusal consumed the capability: %v", err)
	}
}

// A state claiming another profile is not cleaned up, so nothing proves its retirement.
func TestProfileAwareCleanupRefusesWrongOwner(t *testing.T) {
	f := newTunnelFixture(t)

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.publishedSingle()
	state.tunnelProfile = tunnelTestProfile

	f.labs.mu.Lock()
	err := f.labs.clearTunnelLocked(context.Background(), f.lab)
	f.labs.mu.Unlock()

	if !errors.Is(err, errLabUncertain) || f.tunnels.cleanups != 0 || f.labs.tunnelStates.lookupPublished(f.lab.ProfileID) != state {
		t.Fatalf("cleanup of a wrong owner: %v, %d cleanups", err, f.tunnels.cleanups)
	}
}

func TestProfileAwareCandidateRecordRefusesWrongNamespace(t *testing.T) {
	f, _, req := newVerifiedCandidateFixture(t)

	candidate, err := runCandidateRequest(f, req)
	if err != nil {
		t.Fatal(err)
	}

	records := len(f.labs.candidateRetirements)
	candidate.Namespace = "egresslab-lab-00000000000000ff"

	f.labs.mu.Lock()
	err = f.labs.rememberCandidateLocked(candidate)
	f.labs.mu.Unlock()

	if !errors.Is(err, errLabUncertain) || len(f.labs.candidateRetirements) != records {
		t.Fatalf("a candidate for another namespace: %v", err)
	}
}
