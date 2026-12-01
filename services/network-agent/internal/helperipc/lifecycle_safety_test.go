package helperipc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// Test only: production has no way back from a safety transition.
func (s *lifecycleSafety) setClosedForTest(value bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.closed = value
}

func (s *lifecycleSafety) setBlockedForTest(value bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.blocked = value
}

func (s *lifecycleSafety) containedCountForTest() int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return len(s.contained)
}

func TestLifecycleSafetyTransitions(t *testing.T) {
	var s lifecycleSafety

	if s.isClosed() || s.creationBlocked() || !s.allowsAuthorization() {
		t.Fatal("invalid initial safety state")
	}

	s.blockNewCreation()

	if !s.creationBlocked() || s.isClosed() || s.allowsAuthorization() {
		t.Fatal("creation block failed")
	}

	if s.isContained(lifecycleProfile) {
		t.Fatal("a creation block contained a profile")
	}

	s.containProfiles(lifecycleProfile)

	if !s.isContained(lifecycleProfile) || s.isContained(tunnelTestProfile) {
		t.Fatal("incorrect containment scope")
	}

	s.containProfiles(tunnelTestProfile)
	s.beginShutdown()
	s.beginShutdown()

	if !s.isClosed() || !s.creationBlocked() || s.allowsAuthorization() || !s.isContained(lifecycleProfile) ||
		!s.isContained(tunnelTestProfile) {
		t.Fatal("a safety transition was lost")
	}

	var closedOnly lifecycleSafety
	closedOnly.beginShutdown()

	if closedOnly.allowsAuthorization() || closedOnly.creationBlocked() {
		t.Fatal("shutdown alone must refuse authorization without blocking creation")
	}

	var containedOnly lifecycleSafety
	containedOnly.containProfiles()

	if !containedOnly.creationBlocked() || containedOnly.containedCountForTest() != 0 {
		t.Fatal("containment of no profile must still block creation")
	}
}

func TestLifecycleSafetyConcurrentContainment(t *testing.T) {
	var s lifecycleSafety
	var wg sync.WaitGroup

	for i := range 32 {
		wg.Add(1)

		go func(index int) {
			defer wg.Done()

			profile := lifecycleProfile
			if index%2 == 1 {
				profile = tunnelTestProfile
			}

			for range 100 {
				s.containProfiles(profile)

				if !s.isContained(profile) || s.allowsAuthorization() {
					t.Error("containment was lost")
					return
				}

				_ = s.isClosed()
			}

			s.beginShutdown()
		}(i)
	}

	wg.Wait()

	if !s.isClosed() || !s.creationBlocked() || s.containedCountForTest() != 2 {
		t.Fatal("concurrent safety state lost")
	}
}

func TestLifecycleSafetyShutdownBeforeCleanup(t *testing.T) {
	f := newTunnelFixture(t)
	done := make(chan error, 1)

	f.labs.mu.Lock()

	func() {
		defer f.labs.mu.Unlock()

		go func() { done <- f.labs.Close() }()

		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()

		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()

		for !f.labs.safety.isClosed() {
			select {
			case <-deadline.C:
				t.Fatal("shutdown did not publish closed")
			case <-tick.C:
			}
		}

		if f.labs.safety.allowsAuthorization() {
			t.Fatal("shutdown still allows authorization")
		}

		if _, err := f.labs.snapshot(); !errors.Is(err, errLabUnavailable) {
			t.Fatalf("snapshot during shutdown: %v", err)
		}

		select {
		case err := <-done:
			t.Fatalf("cleanup bypassed the lifecycle lock: %v", err)
		default:
		}

		if f.backend.deleted != 0 {
			t.Fatal("cleanup started before the operation ended")
		}
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not finish")
	}

	if f.labs.labs.count() != 0 || f.backend.deleted != 1 {
		t.Fatal("shutdown cleanup incomplete")
	}

	if _, err := f.execute(f.connectRequest()); !errors.Is(err, errLabUnavailable) {
		t.Fatalf("operation accepted after shutdown: %v", err)
	}
}

func TestLifecycleSafetyContainmentPreservesOwnership(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

	f.labs.mu.Lock()
	err := f.labs.containPreparedOwnershipLocked()
	f.labs.mu.Unlock()

	if !errors.Is(err, errLabUncertain) || !f.labs.safety.isContained(f.lab.ProfileID) {
		t.Fatal("ownership not contained")
	}

	if state.preparedLease != nil {
		t.Fatal("a contained attempt kept its authorization")
	}

	if _, err := f.execute(existingLabRequest(OpDeleteLab, f.lab)); !errors.Is(err, errLabUncertain) {
		t.Fatalf("contained deletion: %v", err)
	}

	if backend.cleanups != 0 || f.labs.tunnelStates.lookupPublished(f.lab.ProfileID) != state {
		t.Fatal("contained ownership was cleaned up or forgotten")
	}

	if record := f.labs.candidateRetirementSnapshot(preparation.Intent.ReservationNonce); record == nil || record.retired {
		t.Fatal("containment produced retirement proof")
	}
}

func TestLifecycleSafetyBlockAllowsRevocation(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	f.labs.safety.blockNewCreation()

	result, err := runRevokeLease(f, revokeRequest(t, f, preparation))
	if err != nil || !result.GenerationRetired {
		t.Fatalf("valid revocation blocked: %v", err)
	}

	if !f.labs.safety.creationBlocked() {
		t.Fatal("cleanup reset the creation block")
	}
}

func TestLifecycleSafetyClosedRefusesRevocation(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	plane := newPreparedTestPlane(t, state.preparedLease)
	state.proxyPlane.Store(plane)

	req := revokeRequest(t, f, preparation)
	f.labs.safety.beginShutdown()

	// A busy lifecycle: only the check before the preemption keeps the streams.
	f.labs.mu.Lock()
	_, err := runRevokeLease(f, req)
	f.labs.mu.Unlock()

	if !errors.Is(err, errLabUnavailable) || backend.cleanups != 0 || plane.ctx.Err() != nil {
		t.Fatalf("revocation after shutdown: %v", err)
	}
}

func TestLifecycleSafetyClosedRefusesPolicy(t *testing.T) {
	f, _ := newGenerationProbeFixture(t)

	f.labs.safety.beginShutdown()

	if _, err := f.labs.readMultiProbePolicy(context.Background(), f.verifier, multiProbeTestRuntimeID); !errors.Is(err,
		errLabUnavailable) {
		t.Fatalf("policy available after shutdown: %v", err)
	}
}

func TestGlobalBlockCancelsAllWindows(t *testing.T) {
	var safety lifecycleSafety

	for range 2 {
		ctx, release, err := safety.registerTrafficWindow(context.Background())
		if err != nil {
			t.Fatal(err)
		}

		defer release()

		defer func() {
			if ctx.Err() == nil {
				t.Error("a traffic window stayed active")
			}
		}()
	}

	safety.blockNewCreation()

	if _, release, err := safety.registerTrafficWindow(context.Background()); release != nil ||
		!errors.Is(err, errLabAuthorization) {
		t.Fatalf("a window admitted after the block: %v", err)
	}
}

func TestProfileContainmentCancelsWindows(t *testing.T) {
	var safety lifecycleSafety

	ctx, release, err := safety.registerTrafficWindow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	safety.containProfiles(lifecycleProfile)

	if ctx.Err() == nil || len(safety.activeWindows) != 0 {
		t.Fatal("a profile containment left a window running")
	}
}
