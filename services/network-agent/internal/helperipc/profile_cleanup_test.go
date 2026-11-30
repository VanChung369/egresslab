package helperipc

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestProfileCleanupMissingRegistryRefusesDelete(t *testing.T) {
	f := newTunnelFixture(t)

	lab, err := f.execute(f.connectRequest())
	if err != nil {
		t.Fatal(err)
	}

	r := &f.labs.tunnelStates
	state := r.publishedSingle()
	plane := newProxyPlane(context.Background(), lab.ProfileID, testLeaseReservation)
	state.proxyPlane.Store(plane)
	state.preparedLease = &preparedEgressLease{}
	r.dropForTest(lab.ProfileID)

	if _, err := f.execute(existingLabRequest(OpDeleteLab, lab)); !errors.Is(err, errLabUncertain) {
		t.Fatalf("delete: %v", err)
	}

	if f.backend.deleted != 0 || f.tunnels.cleanups != 0 || r.publishedSingle() != state || !f.labs.safety.creationBlocked() {
		t.Fatal("inconsistent ownership reached a cleanup, or was not contained")
	}

	if plane.ctx.Err() == nil || state.proxyPlane.Load() != nil || state.preparedLease != nil {
		t.Fatal("containment left the detached state's streams or lease")
	}
}

func TestProfileCleanupOtherLabPreservesState(t *testing.T) {
	f := newTunnelFixture(t)
	other := f.createLab(t, tunnelTestProfile)

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.publishedSingle()
	candidate := &localEgressCandidate{}
	candidate.info.ProfileID = f.lab.ProfileID
	state.localCandidate = candidate

	if _, err := f.execute(existingLabRequest(OpDeleteLab, other)); err != nil {
		t.Fatal(err)
	}

	if f.labs.tunnelStates.publishedSingle() != state || state.localCandidate != candidate || f.tunnels.cleanups != 0 ||
		f.labs.safety.creationBlocked() {
		t.Fatal("deleting another lab touched the tunnel")
	}
}

func TestProfileCleanupClearsRetiredAuthorization(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.publishedSingle()
	if state.preparedLease == nil {
		t.Fatal("missing prepared lease")
	}

	plane := newProxyPlane(context.Background(), f.lab.ProfileID, testLeaseReservation)
	state.proxyPlane.Store(plane)

	if _, err := f.execute(existingLabRequest(OpDisconnect, f.lab)); err != nil {
		t.Fatal(err)
	}

	if state.verifiedEvidence != nil || state.localCandidate != nil || state.preparedLease != nil ||
		state.proxyPlane.Load() != nil || plane.ctx.Err() == nil {
		t.Fatal("authorization survived the state's retirement")
	}

	if record := f.labs.candidateRetirements[preparation.Intent.ReservationNonce]; record == nil || !record.retired {
		t.Fatal("retirement proof lost")
	}
}

// While a keeper holds the lock, a release preempts only its own reservation's streams.
func TestProfileRevocationDoesNotCancelUnrelatedPlane(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	expected := *revokeRequest(t, f, preparation).Intent

	plane := newProxyPlane(context.Background(), expected.ProfileID, expected.ReservationID)
	plane.revocationIntent = expected
	f.labs.tunnelStates.publishedSingle().proxyPlane.Store(plane)
	t.Cleanup(plane.cancel)

	// The last one is the plane's own release, so it runs last.
	for _, mode := range []string{"another profile", "another generation", "another reservation", "its own"} {
		t.Run(mode, func(t *testing.T) {
			requested := expected

			switch mode {
			case "another profile":
				requested.ProfileID = tunnelTestProfile
			case "another generation":
				requested.TunnelGeneration = ipcGenerationB
			case "another reservation":
				requested.ReservationID = "reservation_ffffffffffffffffffffffffffffffff"
			}

			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()

			f.labs.mu.Lock()
			unlock := f.labs.lockPreemptingProxyStreams(ctx, requested, true)
			f.labs.mu.Unlock()

			if unlock != nil {
				unlock()
				t.Fatal("lock taken past the keeper")
			}

			if f.labs.proxyReleases.waiting(requested) {
				t.Fatal("the barrier leaked")
			}

			if canceled := plane.ctx.Err() != nil; canceled != (mode == "its own") {
				t.Fatalf("plane canceled: %v", canceled)
			}
		})
	}
}

// Another reservation's release does not give up at once: it takes the lock in the gap between two
// of the keeper's windows, still without cancelling the plane.
func TestProfileRevocationWaitsForAGapBesideAnotherPlane(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	expected := *revokeRequest(t, f, preparation).Intent

	plane := newProxyPlane(context.Background(), expected.ProfileID, expected.ReservationID)
	plane.revocationIntent = expected
	f.labs.tunnelStates.publishedSingle().proxyPlane.Store(plane)
	t.Cleanup(plane.cancel)

	other := expected
	other.ReservationID = "reservation_ffffffffffffffffffffffffffffffff"

	var halted atomic.Bool

	f.labs.mu.Lock()
	time.AfterFunc(100*time.Millisecond, func() { // the keeper's window ends
		halted.Store(f.labs.proxyReleases.waiting(expected))
		f.labs.mu.Unlock()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	unlock := f.labs.lockPreemptingProxyStreams(ctx, other, true)
	if unlock == nil {
		t.Fatal("the gap was missed")
	}
	unlock()

	if plane.ctx.Err() != nil || halted.Load() || f.labs.proxyReleases.waiting(other) {
		t.Fatal("another reservation's release cancelled the plane, kept its streams out, or leaked")
	}
}

func TestProfileVerifyMissingRegistryContains(t *testing.T) {
	f := newTunnelFixture(t)

	lab, err := f.execute(f.connectRequest())
	if err != nil {
		t.Fatal(err)
	}

	f.labs.tunnelStates.dropForTest(lab.ProfileID)

	if _, err := f.execute(existingLabRequest(OpVerifyLab, lab)); !errors.Is(err, errLabUncertain) ||
		f.tunnels.verifies != 0 || f.tunnels.cleanups != 0 || !f.labs.safety.creationBlocked() {
		t.Fatalf("verify without a registry entry: %v", err)
	}
}

func TestProfileCleanupRefusesInconsistentRegistries(t *testing.T) {
	t.Run("a configured lab without any state", func(t *testing.T) {
		f := newTunnelFixture(t)

		lab, err := f.execute(f.connectRequest())
		if err != nil {
			t.Fatal(err)
		}

		r := &f.labs.tunnelStates
		r.dropForTest(lab.ProfileID)
		r.published.Store(nil)

		if _, err := f.execute(existingLabRequest(OpDeleteLab, lab)); !errors.Is(err, errLabUncertain) ||
			f.backend.deleted != 0 || !f.labs.safety.creationBlocked() {
			t.Fatalf("delete of a configured lab without state: %v", err)
		}

		// The lab is faulted now; a retry, and shutdown, still leave its namespace for recovery.
		if _, err := f.execute(existingLabRequest(OpDeleteLab, lab)); !errors.Is(err, errLabUncertain) || f.backend.deleted != 0 {
			t.Fatalf("retried delete: %v", err)
		}

		if err := f.labs.Close(); err == nil || f.backend.deleted != 0 {
			t.Fatalf("shutdown deleted a contained lab: %v", err)
		}
	})

	t.Run("a registered state that is not published", func(t *testing.T) {
		f := newTunnelFixture(t)
		other := f.createLab(t, tunnelTestProfile)

		if _, err := f.execute(f.connectRequest()); err != nil {
			t.Fatal(err)
		}

		state := f.labs.tunnelStates.byProfile[f.lab.ProfileID]
		plane := newProxyPlane(context.Background(), f.lab.ProfileID, testLeaseReservation)
		state.proxyPlane.Store(plane)
		state.preparedLease = &preparedEgressLease{}
		f.labs.tunnelStates.published.Store(nil)

		// Even another lab, with no tunnel of its own, is not deleted beside that.
		if _, err := f.execute(existingLabRequest(OpDeleteLab, other)); !errors.Is(err, errLabUncertain) ||
			f.backend.deleted != 0 || !f.labs.safety.creationBlocked() {
			t.Fatalf("delete beside an unpublished registered state: %v", err)
		}

		if plane.ctx.Err() == nil || state.proxyPlane.Load() != nil || state.preparedLease != nil {
			t.Fatal("containment left the unpublished state's streams or lease")
		}

		if f.tunnels.cleanups != 0 || f.labs.tunnelStates.byProfile[f.lab.ProfileID] != state {
			t.Fatal("the unpublished attempt was cleaned up or forgotten")
		}
	})
}

// Two candidates of one generation: the older one's release would retire the generation under the
// other's prepared lease, so it waits for that lease's own release, which retires both.
func TestRevokeOlderCandidateBesideAPreparedLease(t *testing.T) {
	f, backend, req := newVerifiedCandidateFixture(t)

	first, err := runCandidateRequest(f, req)
	if err != nil {
		t.Fatal(err)
	}

	probe := f.mint(generationProbeIntent(t, f.lab, backend.pin.String(), ipcGenerationA))
	if _, err := f.labs.executeMultiProbe(context.Background(), probe, f.verifier); err != nil {
		t.Fatal(err)
	}

	intent, err := candidateIntentFromEvidence(f.labs.tunnelStates.current().verifiedEvidence)
	if err != nil {
		t.Fatal(err)
	}

	second, err := runCandidateRequest(f, f.mint(intent))
	if err != nil {
		t.Fatal(err)
	}

	secondBinding, err := prepareLeaseIntent(second, testLeaseAuthority, testLeaseReservation)
	if err != nil {
		t.Fatal(err)
	}

	secondPreparation := f.mint(secondBinding)
	if _, err := runPrepareLease(f, secondPreparation); err != nil {
		t.Fatal(err)
	}

	firstBinding, err := prepareLeaseIntent(first, testLeaseAuthority, "reservation_ffffffffffffffffffffffffffffffff")
	if err != nil {
		t.Fatal(err)
	}

	firstRelease := revokeRequest(t, f, f.mint(firstBinding))

	if _, err := runRevokeLease(f, firstRelease); !errors.Is(err, errLabBusy) || backend.cleanups != 0 ||
		f.labs.tunnelStates.current().preparedLease == nil {
		t.Fatalf("older candidate's release beside a prepared lease: %v", err)
	}

	if result, err := runRevokeLease(f, revokeRequest(t, f, secondPreparation)); err != nil || !result.GenerationRetired {
		t.Fatalf("the prepared lease's release: %v", err)
	}

	if result, err := runRevokeLease(f, firstRelease); err != nil || !result.GenerationRetired || backend.cleanups != 1 {
		t.Fatalf("the older candidate after the generation retired: %v", err)
	}
}

func TestProfileRevocationBarrierIgnoresAnotherPlane(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	expected := *revokeRequest(t, f, preparation).Intent
	other := expected
	other.ReservationID = "reservation_ffffffffffffffffffffffffffffffff"

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan func(), 1)

	f.labs.mu.Lock()
	go func() { done <- f.labs.lockPreemptingProxyStreams(ctx, expected, true) }()

	waitFor := func(what string, ok func() bool) {
		t.Helper()

		for deadline := time.Now().Add(2 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}

	waitFor("no barrier without a plane", func() bool { return f.labs.proxyReleases.waiting(expected) })

	plane := newProxyPlane(context.Background(), other.ProfileID, other.ReservationID)
	plane.revocationIntent = other
	f.labs.tunnelStates.publishedSingle().proxyPlane.Store(plane)
	t.Cleanup(plane.cancel)

	time.Sleep(60 * time.Millisecond)

	if !f.labs.proxyReleases.waiting(expected) || f.labs.proxyReleases.waiting(other) {
		t.Fatal("incorrect barrier scope")
	}

	cancel()
	if unlock := <-done; unlock != nil {
		unlock()
		t.Fatal("lock taken past the holder")
	}
	f.labs.mu.Unlock()

	if plane.ctx.Err() != nil || f.labs.proxyReleases.waiting(expected) || f.labs.proxyReleases.waiting(other) {
		t.Fatal("another reservation's plane cancelled, or a barrier leaked")
	}
}

// One tunnel at most: an extra registered state is inconsistent even beside a correct one.
func TestProfileVerifyRefusesAnOrphanEntry(t *testing.T) {
	f := newTunnelFixture(t)

	lab, err := f.execute(f.connectRequest())
	if err != nil {
		t.Fatal(err)
	}

	f.labs.tunnelStates.setForTest(tunnelTestProfile, &profileTunnelState{tunnelProfile: tunnelTestProfile})

	if _, err := f.execute(existingLabRequest(OpVerifyLab, lab)); !errors.Is(err, errLabUncertain) ||
		f.tunnels.verifies != 0 || !f.labs.safety.creationBlocked() {
		t.Fatalf("verify beside an orphan entry: %v", err)
	}
}
