package helperipc

import (
	"context"
	"errors"
	"testing"
)

func requireNoRetirementProof(t *testing.T, f *tunnelFixture, preparation Request) {
	t.Helper()

	if record := f.labs.candidateRetirements[preparation.Intent.ReservationNonce]; record == nil || record.retired {
		t.Fatalf("retirement record %+v", record)
	}

	if _, err := runRevokeLease(f, revokeRequest(t, f, preparation)); labCode(err) != CodeStateUncertain {
		t.Fatalf("a contradicted generation was confirmed retired: %v", err)
	}
}

func TestGenerationChangeBeforeTheCandidateReservation(t *testing.T) {
	f, backend, req := newVerifiedCandidateFixture(t)
	backend.generation = ipcGenerationB

	if _, err := runCandidateRequest(f, req); err == nil || len(f.labs.candidateRetirements) != 0 ||
		f.labs.tunnelStates.current().localCandidate != nil {
		t.Fatalf("candidate reserved on a changed generation: %v", err)
	}
}

func TestGenerationChangeBeforeTheLeasePreparation(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)
	backend.generation = ipcGenerationB

	if _, err := runPrepareLease(f, preparation); labCode(err) != CodeStateUncertain ||
		f.labs.tunnelStates.current().preparedLease != nil || !f.labs.tunnelStates.current().candidateGenerationContradicted {
		t.Fatalf("lease prepared on a changed generation: %v", err)
	}

	backend.generation = ipcGenerationA

	if _, err := f.execute(labRequest(OpDeleteLab, f.lab)); labCode(err) != CodeStateUncertain || backend.cleanups != 1 {
		t.Fatalf("cleanup after a contradiction: %v", err)
	}

	requireNoRetirementProof(t, f, preparation)
}

func TestGenerationChangeBeforeTheTrafficWindow(t *testing.T) {
	f, windows, preparation, result := newTrafficWindowFixture(t)
	windows.generation = ipcGenerationB

	ran := false
	err := f.labs.WithPreparedTrafficWindow(context.Background(), result.ReservationID, 1001,
		func(context.Context) error { ran = true; return nil })

	if err == nil || ran || windows.opened != 0 || f.labs.tunnelStates.current().preparedLease != nil ||
		f.labs.labs.peek(f.lab.ProfileID).State != LabFaulted {
		t.Fatalf("traffic on a changed generation: %v ran=%v opened=%d", err, ran, windows.opened)
	}

	requireNoRetirementProof(t, f, preparation)
}

func TestContradictionOutlivesBackendErrors(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)
	unreadable := &unreadableGenerationBackend{fakeGenerationProbeBackend: backend}
	f.labs.tunnels, f.labs.multiProbes, f.labs.generationProbes = unreadable, unreadable, unreadable
	state := f.labs.tunnelStates.current()

	backend.generation = ipcGenerationB
	if _, err := f.labs.currentGenerationLocked(context.Background(), f.lab); err != nil || !state.candidateGenerationContradicted {
		t.Fatalf("contradiction not recorded: %v", err)
	}

	unreadable.unreadable = true
	if _, err := f.labs.currentGenerationLocked(context.Background(), f.lab); err == nil || !state.candidateGenerationContradicted {
		t.Fatal("an unreadable generation cleared the contradiction")
	}

	unreadable.unreadable = false
	backend.generation = ipcGenerationA
	if current, err := f.labs.currentGenerationLocked(context.Background(), f.lab); err != nil || current != ipcGenerationA ||
		!state.candidateGenerationContradicted {
		t.Fatal("the original generation cleared the contradiction")
	}

	backend.cleanupErr = errors.New("synthetic cleanup failure")
	if _, err := f.execute(labRequest(OpDisconnect, f.lab)); labCode(err) != CodeStateUncertain ||
		f.labs.tunnelStates.current() != state || !state.candidateGenerationContradicted {
		t.Fatalf("a failed cleanup cleared the contradiction: %v", err)
	}

	backend.cleanupErr = nil
	if _, err := f.execute(labRequest(OpDisconnect, f.lab)); labCode(err) != CodeStateUncertain || backend.cleanups != 2 {
		t.Fatalf("cleanup after a contradiction: %v", err)
	}

	requireNoRetirementProof(t, f, preparation)
}
