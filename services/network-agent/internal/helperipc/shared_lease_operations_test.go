package helperipc

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSharedLeaseOperationsBesideReader(t *testing.T) {
	f, backend, reservation := newVerifiedCandidateFixture(t)

	release, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
	if !ok {
		t.Fatal("foreign reader refused")
	}
	defer release()

	candidate, err := runCandidateRequest(f, reservation)
	if err != nil || !candidate.valid() {
		t.Fatalf("candidate blocked: %v", err)
	}

	intent, err := prepareLeaseIntent(candidate, testLeaseAuthority, testLeaseReservation)
	if err != nil {
		t.Fatal(err)
	}

	preparation := f.mint(intent)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatalf("preparation blocked: %v", err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease
	p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
	calls := backend.calls

	if err := f.labs.monitorPreparedOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	if backend.calls != calls+1 {
		t.Fatal("a foreign reader blocked the monitor")
	}

	result, err := runRevokeLease(f, revokeRequest(t, f, preparation))
	if err != nil || !result.GenerationRetired || backend.cleanups != 1 {
		t.Fatalf("a foreign reader blocked the release: %v", err)
	}

	if record := f.labs.candidateRetirementSnapshot(reservation.Capability.Claims.Nonce); record == nil || !record.retired {
		t.Fatal("retirement proof missing")
	}

	if state.preparedLease != nil || state.localCandidate != nil || state.verifiedEvidence != nil {
		t.Fatal("authorization survived retirement")
	}
}

type leaseCommitVerifyBackend struct {
	TunnelBackend

	beforeVerify func()
}

func (b *leaseCommitVerifyBackend) VerifyConfigured(ctx context.Context, namespace string) error {
	b.beforeVerify()

	return b.TunnelBackend.VerifyConfigured(ctx, namespace)
}

func TestSharedLeaseCommitRefusesContainment(t *testing.T) {
	t.Run("candidate", func(t *testing.T) {
		f, backend, req := newVerifiedCandidateFixture(t)

		f.labs.tunnels = &leaseCommitVerifyBackend{
			TunnelBackend: backend,
			beforeVerify:  func() { _ = f.labs.requestOwnershipContainmentLocked() },
		}

		state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

		result, err := runCandidateRequest(f, req)
		if result.valid() || !errors.Is(err, errLabUncertain) {
			t.Fatalf("a candidate survived containment: %v", err)
		}

		if state.localCandidate != nil || f.labs.candidateRetirementSnapshot(req.Capability.Claims.Nonce) != nil ||
			backend.cleanups != 0 {
			t.Fatal("a contained candidate was committed")
		}
	})

	t.Run("preparation", func(t *testing.T) {
		f, backend, req := newPreparedLeaseFixture(t)

		f.labs.tunnels = &leaseCommitVerifyBackend{
			TunnelBackend: backend,
			beforeVerify:  func() { _ = f.labs.requestOwnershipContainmentLocked() },
		}

		state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

		if _, err := runPrepareLease(f, req); !errors.Is(err, errLabUncertain) {
			t.Fatalf("a preparation survived containment: %v", err)
		}

		record := f.labs.candidateRetirementSnapshot(req.Intent.ReservationNonce)
		if state.preparedLease != nil || record == nil || record.retired ||
			record.reservationID != req.Intent.ReservationID || record.preparationNonce != req.Capability.Claims.Nonce {
			t.Fatal("invalid preparation containment")
		}

		if backend.cleanups != 0 {
			t.Fatal("a contained preparation cleaned up")
		}
	})
}

func TestSharedMonitorRefusesLateRenewal(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease
	p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
	health := p.monitor

	release, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
	if !ok {
		t.Fatal("foreign reader refused")
	}

	backend.mutate = func(*MultiProbeObservation) { _ = f.labs.requestOwnershipContainmentLocked() }

	err := f.labs.monitorPreparedOnce(context.Background())

	// The other reader still holds the finalization off.
	preserved := state.preparedLease == p && p.monitor == health && f.labs.safety.hasPendingContainment()

	release()

	if !errors.Is(err, errLabUncertain) || !preserved {
		t.Fatalf("the monitor renewed under containment: %v", err)
	}

	if state.preparedLease != nil || backend.cleanups != 0 || f.labs.safety.hasPendingContainment() {
		t.Fatal("invalid containment finalization")
	}

	if record := f.labs.candidateRetirementSnapshot(preparation.Intent.ReservationNonce); record == nil || record.retired {
		t.Fatal("the monitor created an unsafe retirement proof")
	}
}

// A containment begun during the release's generation read stops it before its capability is consumed.
func TestSharedRevocationRefusesLateContainment(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	f.labs.generationProbes = &containingGenerationBackend{
		fakeGenerationProbeBackend: backend,
		contain:                    f.labs.safety.beginOwnershipContainment,
	}

	req := revokeRequest(t, f, preparation)

	if _, err := runRevokeLease(f, req); !errors.Is(err, errLabUncertain) {
		t.Fatalf("revocation beside a late containment: %v", err)
	}

	if err := f.verifier.VerifyAndConsume(*req.Capability, *req.Intent); err != nil {
		t.Fatalf("the refused revocation consumed its capability: %v", err)
	}

	record := f.labs.candidateRetirementSnapshot(preparation.Intent.ReservationNonce)
	if backend.cleanups != 0 || record == nil || record.retired {
		t.Fatal("a contained revocation cleaned up or retired")
	}
}

// A containment begun during the generation read stops the operation before its capability is
// consumed.
func TestSharedLeaseConsumptionRefusesContainment(t *testing.T) {
	for _, mode := range []string{"candidate", "preparation"} {
		t.Run(mode, func(t *testing.T) {
			var (
				f       *tunnelFixture
				backend *fakeGenerationProbeBackend
				req     Request
				run     func() error
			)

			if mode == "candidate" {
				f, backend, req = newVerifiedCandidateFixture(t)
				run = func() error { _, err := runCandidateRequest(f, req); return err }
			} else {
				f, backend, req = newPreparedLeaseFixture(t)
				run = func() error { _, err := runPrepareLease(f, req); return err }
			}

			f.labs.generationProbes = &containingGenerationBackend{
				fakeGenerationProbeBackend: backend,
				contain:                    f.labs.safety.beginOwnershipContainment,
			}

			if err := run(); !errors.Is(err, errLabUncertain) {
				t.Fatalf("%s beside a late containment: %v", mode, err)
			}

			if err := f.verifier.VerifyAndConsume(*req.Capability, *req.Intent); err != nil {
				t.Fatalf("the refused %s consumed its capability: %v", mode, err)
			}

			if mode == "preparation" {
				if record := f.labs.candidateRetirementSnapshot(req.Intent.ReservationNonce); record == nil ||
					record.preparationNonce != "" {
					t.Fatal("a refused preparation was bound")
				}
			}
		})
	}
}

func TestSharedCandidateRefusesBlock(t *testing.T) {
	f, backend, req := newVerifiedCandidateFixture(t)

	f.labs.tunnels = &leaseCommitVerifyBackend{TunnelBackend: backend, beforeVerify: f.labs.safety.blockNewCreation}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

	if result, err := runCandidateRequest(f, req); result.valid() || !errors.Is(err, errLabUncertain) {
		t.Fatalf("a candidate published after a block: %v", err)
	}

	if state.localCandidate != nil || f.labs.candidateRetirementSnapshot(req.Capability.Claims.Nonce) != nil {
		t.Fatal("a blocked candidate was committed")
	}
}

func TestSharedMonitorDivergenceBesideReader(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease

	release, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
	if !ok {
		t.Fatal("foreign reader refused")
	}

	f.labs.tunnelStates.dropForTest(f.lab.ProfileID)

	err := f.labs.monitorPreparedOnce(context.Background())
	preserved := state.preparedLease == p && f.labs.safety.hasPendingContainment()

	release()

	if !errors.Is(err, errLabUncertain) || !preserved {
		t.Fatalf("the monitor's divergence was not contained beside a reader, or finalized under it: %v", err)
	}

	if f.labs.safety.hasPendingContainment() || state.preparedLease != nil {
		t.Fatal("the last reader did not finalize")
	}
}

func TestSharedMonitorStopsBeforeProbe(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	f.labs.generationProbes = &containingGenerationBackend{
		fakeGenerationProbeBackend: backend,
		contain:                    f.labs.safety.beginOwnershipContainment,
	}

	calls := backend.calls

	if err := f.labs.monitorPreparedOnce(context.Background()); !errors.Is(err, errLabUncertain) || backend.calls != calls {
		t.Fatalf("the monitor probed under containment: %v", err)
	}
}

func TestSharedMonitorUnansweredRefusesContainment(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease
	p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	backend.probeErr = ErrProbeSourceUnavailable
	f.labs.generationProbes = &containingGenerationBackend{
		fakeGenerationProbeBackend: backend,
		contain:                    f.labs.safety.beginOwnershipContainment,
		skip:                       1,
	}

	if err := f.labs.monitorPreparedOnce(context.Background()); !errors.Is(err, errLabUncertain) || !p.monitor.recheckAt.IsZero() {
		t.Fatalf("an unanswered check was scheduled under containment: %v", err)
	}

	if backend.cleanups != 0 {
		t.Fatal("the contained monitor cleaned up")
	}
}

// A containment begun after the last check, during the generation read just before the commit, still
// publishes nothing.
func TestSharedLeaseRefusesLateCommit(t *testing.T) {
	for _, mode := range []string{"candidate", "preparation", "monitor"} {
		t.Run(mode, func(t *testing.T) {
			var (
				f       *tunnelFixture
				backend *fakeGenerationProbeBackend
				req     Request
			)

			if mode == "candidate" {
				f, backend, req = newVerifiedCandidateFixture(t)
			} else {
				f, backend, req = newPreparedLeaseFixture(t)
			}

			if mode == "monitor" {
				if _, err := runPrepareLease(f, req); err != nil {
					t.Fatal(err)
				}
			}

			state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

			var p *preparedEgressLease
			var health egressMonitorHealth

			if mode == "monitor" {
				p = state.preparedLease
				p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
				health = p.monitor
			}

			f.labs.generationProbes = &containingGenerationBackend{
				fakeGenerationProbeBackend: backend,
				contain:                    f.labs.safety.beginOwnershipContainment,
				skip:                       1,
			}

			var err error

			switch mode {
			case "candidate":
				_, err = runCandidateRequest(f, req)
			case "preparation":
				_, err = runPrepareLease(f, req)
			case "monitor":
				err = f.labs.monitorPreparedOnce(context.Background())
			}

			if !errors.Is(err, errLabUncertain) {
				t.Fatalf("%s beside a containment before its commit: %v", mode, err)
			}

			switch mode {
			case "candidate":
				if state.localCandidate != nil || f.labs.candidateRetirementSnapshot(req.Capability.Claims.Nonce) != nil {
					t.Fatal("a candidate was published after the containment")
				}
			case "preparation":
				if state.preparedLease != nil {
					t.Fatal("a lease was published after the containment")
				}
			case "monitor":
				if p.monitor != health {
					t.Fatal("the health was renewed after the containment")
				}
			}

			if backend.cleanups != 0 {
				t.Fatal("a contained operation cleaned up")
			}
		})
	}
}

// An unchecked release is answered as such beside another profile's reader, not as busy.
func TestSharedForgedReleaseBesideReader(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	release, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
	if !ok {
		t.Fatal("foreign reader refused")
	}
	defer release()

	forged := revokeRequest(t, f, preparation)
	forged.Capability.Signature = preparation.Capability.Signature

	if _, err := runRevokeLease(f, forged); !errors.Is(err, errLabAuthorization) || backend.cleanups != 0 {
		t.Fatalf("forged release beside a reader: %v", err)
	}
}
