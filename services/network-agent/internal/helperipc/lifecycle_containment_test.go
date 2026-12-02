package helperipc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestLifecycleContainmentDrainsReaders(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	lease := state.preparedLease
	plane := newPreparedTestPlane(t, lease)
	state.proxyPlane.Store(plane)

	a, ok := f.labs.tryLockProfileOperationMode(f.lab.ProfileID, profileOperationMetadata)
	if !ok {
		t.Fatal("first reader refused")
	}

	b, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
	if !ok {
		a()
		t.Fatal("second reader refused")
	}

	var onceA, onceB sync.Once

	releaseA := func() { onceA.Do(a) }
	releaseB := func() { onceB.Do(b) }

	defer releaseA()
	defer releaseB()

	if err := f.labs.requestOwnershipContainmentLocked(); !errors.Is(err, errLabUncertain) {
		t.Fatal(err)
	}

	if !f.labs.safety.hasLostOwnership() || !f.labs.safety.hasPendingContainment() || f.labs.safety.allowsAuthorization() {
		t.Fatal("containment not published")
	}

	if plane.ctx.Err() == nil {
		t.Fatal("the plane stayed active")
	}

	if state.preparedLease != lease {
		t.Fatal("phase one changed lease state under readers")
	}

	if release, ok := f.labs.tryLockProfileOperationMode("profile_00000000000000ee", profileOperationMetadata); ok {
		release()
		t.Fatal("an operation started before the finalization")
	}

	releaseA()

	if _, err := f.labs.readMultiProbePolicy(context.Background(), f.verifier, multiProbeTestRuntimeID); !errors.Is(err, errLabUncertain) {
		t.Fatalf("policy of a contained helper: %v", err)
	}

	if !f.labs.safety.hasPendingContainment() || state.preparedLease != lease {
		t.Fatal("the finalization bypassed the remaining reader")
	}

	if _, err := f.labs.snapshot(); !errors.Is(err, errLabBusy) {
		t.Fatalf("snapshot during containment: %v", err)
	}

	releaseB()

	if f.labs.safety.hasPendingContainment() || state.preparedLease != nil || state.proxyPlane.Load() != nil {
		t.Fatal("containment did not finalize")
	}

	if !f.labs.safety.hasLostOwnership() || f.labs.safety.allowsAuthorization() {
		t.Fatal("the finalization reset the quarantine")
	}

	if lab, exists := f.labs.labs.get(f.lab.ProfileID); !exists || lab.State != LabFaulted {
		t.Fatal("contained lab not faulted")
	}

	if record := f.labs.candidateRetirementSnapshot(preparation.Intent.ReservationNonce); record == nil || record.retired {
		t.Fatal("containment created retirement proof")
	}

	for _, op := range []string{OpVerifyLab, OpDeleteLab} {
		if _, err := f.execute(existingLabRequest(op, f.lab)); !errors.Is(err, errLabUncertain) {
			t.Fatalf("%s after the quarantine: %v", op, err)
		}
	}

	if backend.cleanups != 0 {
		t.Fatal("containment touched kernel resources")
	}

	if err := f.labs.Close(); !errors.Is(err, errLabUncertain) {
		t.Fatalf("shutdown of a contained helper: %v", err)
	}

	if backend.cleanups != 0 || f.backend.deleted != 0 {
		t.Fatal("shutdown removed uncertain resources")
	}
}

// A plane whose cleanup is closing it stays published until it is closed, so a block that comes
// meanwhile returns only once its streams are gone.
func TestInvalidationUnpublishesOnlyAClosedPlane(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	plane := newPreparedTestPlane(t, state.preparedLease)
	state.proxyPlane.Store(plane)

	// Holding the plane's mutex stops every close at its first step.
	plane.mu.Lock()
	locked := true

	defer func() {
		if locked {
			plane.mu.Unlock()
		}
	}()

	invalidated := make(chan struct{})

	go func() {
		defer close(invalidated)

		release, ok := f.labs.tryLockProfileOperationMode(f.lab.ProfileID, profileOperationMetadata)
		if !ok {
			t.Error("cleanup guard refused")
			return
		}
		defer release()

		state.invalidateAuthorizationLocked()
	}()

	for deadline := time.Now().Add(100 * time.Millisecond); time.Now().Before(deadline); {
		if state.proxyPlane.Load() != plane {
			t.Fatal("the plane was unpublished before it was closed")
		}

		time.Sleep(time.Millisecond)
	}

	blocked := make(chan bool, 1)

	go func() {
		release, ok := f.labs.tryLockProfileOperationMode("profile_00000000000000ee", profileOperationMetadata)
		if !ok {
			t.Error("block guard refused")
			blocked <- false

			return
		}
		defer release()

		f.labs.blockNewAuthorizationLocked()
		blocked <- plane.ctx.Err() != nil
	}()

	select {
	case <-blocked:
		t.Fatal("the block returned before the plane was closed")
	case <-time.After(50 * time.Millisecond):
	}

	plane.mu.Unlock()
	locked = false

	if !<-blocked {
		t.Fatal("the block returned with the plane open")
	}

	<-invalidated

	select {
	case <-plane.closed:
	default:
		t.Fatal("the plane was not closed")
	}

	if state.proxyPlane.Load() != nil || state.preparedLease != nil {
		t.Fatal("the cleanup left the plane or the lease")
	}
}

func TestProxyAdmissionFollowsSafety(t *testing.T) {
	for name, set := range map[string]func(*lifecycleSafety){
		"closed":         func(s *lifecycleSafety) { s.beginShutdown() },
		"blocked":        func(s *lifecycleSafety) { s.blockNewCreation() },
		"ownership lost": func(s *lifecycleSafety) { s.beginOwnershipContainment() },
	} {
		t.Run(name, func(t *testing.T) {
			f, _, preparation := newPreparedLeaseFixture(t)

			if _, err := runPrepareLease(f, preparation); err != nil {
				t.Fatal(err)
			}

			state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
			plane := newPreparedTestPlane(t, state.preparedLease)
			r := &proxyRequest{ctx: context.Background(), result: make(chan proxyAdmission, 1)}

			set(&f.labs.safety)

			if submitted, err := f.labs.submitAuthorizedProxyRequest(state, plane, r, true); submitted ||
				!errors.Is(err, errLabAuthorization) || state.proxyPlane.Load() != nil || !plane.idle() {
				t.Fatalf("admitted: %v", err)
			}
		})
	}
}

func TestLifecycleContainmentRefusesPublication(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease

	plane := newPreparedTestPlane(t, p)
	replacement := newPreparedTestPlane(t, p)

	defer replacement.close(errLabAuthorization)

	r := &proxyRequest{ctx: context.Background(), result: make(chan proxyAdmission, 1)}

	submitted, err := f.labs.submitAuthorizedProxyRequest(state, plane, r, true)
	if err != nil || !submitted || state.proxyPlane.Load() != plane {
		t.Fatalf("initial publication: %v", err)
	}

	release, ok := f.labs.tryLockProfileOperationMode(f.lab.ProfileID, profileOperationMetadata)
	if !ok {
		t.Fatal("reader refused")
	}
	defer release()

	_ = f.labs.requestOwnershipContainmentLocked()

	for _, publish := range []bool{false, true} {
		submitted, err = f.labs.submitAuthorizedProxyRequest(state, replacement, r, publish)
		if submitted || !errors.Is(err, errLabAuthorization) {
			t.Fatalf("admission after containment: %v", err)
		}
	}

	if state.proxyPlane.Load() != plane || !replacement.idle() {
		t.Fatal("unsafe replacement publication")
	}
}

func TestLifecycleContainmentRefusesRetirementCommit(t *testing.T) {
	for _, mode := range []string{"trusted", "ownership lost", "profile contained"} {
		t.Run(mode, func(t *testing.T) {
			f, _, preparation := newPreparedLeaseFixture(t)

			if _, err := runPrepareLease(f, preparation); err != nil {
				t.Fatal(err)
			}

			state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

			f.labs.mu.Lock()
			state.invalidateAuthorizationLocked()

			switch mode {
			case "ownership lost":
				f.labs.safety.beginOwnershipContainment()
			case "profile contained":
				f.labs.safety.containProfiles(f.lab.ProfileID)
			}

			err := f.labs.retireConfirmedTunnelLocked(f.lab, state, state.candidateGeneration, true)
			f.labs.mu.Unlock()

			record := f.labs.candidateRetirementSnapshot(preparation.Intent.ReservationNonce)
			published := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

			if mode == "trusted" {
				if err != nil || record == nil || !record.retired || published != nil {
					t.Fatalf("a confirmed cleanup was not committed: %v", err)
				}

				return
			}

			if !errors.Is(err, errLabUncertain) || record == nil || record.retired || published != state {
				t.Fatalf("a retirement was committed under containment: %v", err)
			}
		})
	}
}

func TestLifecycleContainmentRevocation(t *testing.T) {
	t.Run("new proof refused", func(t *testing.T) {
		f, backend, preparation := newPreparedLeaseFixture(t)

		if _, err := runPrepareLease(f, preparation); err != nil {
			t.Fatal(err)
		}

		f.labs.mu.Lock()
		_ = f.labs.containPreparedOwnershipLocked()
		f.labs.mu.Unlock()

		req := revokeRequest(t, f, preparation)

		for range 2 {
			if _, err := runRevokeLease(f, req); !errors.Is(err, errLabUncertain) {
				t.Fatalf("revocation of a contained helper, or its capability consumed: %v", err)
			}
		}

		record := f.labs.candidateRetirementSnapshot(preparation.Intent.ReservationNonce)
		if backend.cleanups != 0 || record == nil || record.retired {
			t.Fatal("containment produced a cleanup or a retirement proof")
		}
	})

	t.Run("confirmed receipt kept", func(t *testing.T) {
		f, _, preparation := newPreparedLeaseFixture(t)

		if _, err := runPrepareLease(f, preparation); err != nil {
			t.Fatal(err)
		}

		if result, err := runRevokeLease(f, revokeRequest(t, f, preparation)); err != nil || !result.GenerationRetired {
			t.Fatalf("revocation: %v", err)
		}

		f.labs.mu.Lock()
		_ = f.labs.containPreparedOwnershipLocked()
		f.labs.mu.Unlock()

		if result, err := runRevokeLease(f, revokeRequest(t, f, preparation)); err != nil || !result.GenerationRetired {
			t.Fatalf("a confirmed retirement lost its receipt: %v", err)
		}
	})
}

func TestLifecycleContainmentConcurrentRequests(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)

	var releases []func()

	for _, profile := range []string{f.lab.ProfileID, tunnelTestProfile} {
		release, ok := f.labs.tryLockProfileOperationMode(profile, profileOperationMetadata)
		if !ok {
			t.Fatal("reader refused")
		}

		releases = append(releases, release)
	}

	var wg sync.WaitGroup

	errs := make(chan error, 2)

	for range 2 {
		wg.Add(1)

		go func() {
			defer wg.Done()
			errs <- f.labs.requestOwnershipContainmentLocked()
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		if !errors.Is(err, errLabUncertain) {
			t.Fatal(err)
		}
	}

	if !f.labs.safety.hasPendingContainment() || state.preparedLease == nil {
		t.Fatal("the requests finalized under readers")
	}

	for _, release := range releases {
		release()
	}

	if f.labs.safety.hasPendingContainment() || state.preparedLease != nil || !f.labs.safety.hasLostOwnership() {
		t.Fatal("concurrent requests were not finalized once")
	}

	if err := f.labs.requestOwnershipContainmentLocked(); !errors.Is(err, errLabUncertain) ||
		f.labs.safety.hasPendingContainment() || !f.labs.safety.hasLostOwnership() {
		t.Fatal("a later request reopened or reset the quarantine")
	}
}

func TestLifecycleContainmentDivergentRegistry(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	published := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	lease := published.preparedLease

	authoritative := &profileTunnelState{tunnelProfile: f.lab.ProfileID, namespace: f.lab.Namespace, preparedLease: lease}
	f.labs.tunnelStates.setForTest(f.lab.ProfileID, authoritative)

	planes := map[*profileTunnelState]*proxyPlane{
		published:     newPreparedTestPlane(t, lease),
		authoritative: newPreparedTestPlane(t, lease),
	}

	for state, plane := range planes {
		state.proxyPlane.Store(plane)
	}

	if err := f.labs.containMonitorRegistryDivergence(context.Background()); !errors.Is(err, errLabUncertain) {
		t.Fatalf("divergence not contained: %v", err)
	}

	for state, plane := range planes {
		if plane.ctx.Err() == nil || state.proxyPlane.Load() != nil || state.preparedLease != nil {
			t.Fatal("a state of the divergent registry kept its plane or lease")
		}
	}

	if f.labs.safety.hasPendingContainment() || !f.labs.safety.hasLostOwnership() {
		t.Fatal("the monitor's containment was not finalized")
	}

	if lab, _ := f.labs.labs.get(f.lab.ProfileID); lab.State != LabFaulted {
		t.Fatal("lab not faulted")
	}
}

func TestTunnelOwnershipFailureQuarantinesHelper(t *testing.T) {
	f := newTunnelFixture(t)
	other := f.createLab(t, tunnelTestProfile)

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	f.labs.tunnelStates.dropForTest(f.lab.ProfileID)

	if _, err := f.execute(existingLabRequest(OpDeleteLab, f.lab)); !errors.Is(err, errLabUncertain) {
		t.Fatalf("delete with an inconsistent registry: %v", err)
	}

	if !f.labs.safety.hasLostOwnership() || f.labs.safety.hasPendingContainment() || !f.labs.safety.isContained(other.ProfileID) {
		t.Fatal("the ownership failure did not quarantine the helper")
	}

	if lab, _ := f.labs.labs.get(other.ProfileID); lab.State != LabFaulted {
		t.Fatal("another profile's lab was left healthy")
	}

	if _, err := f.execute(existingLabRequest(OpDeleteLab, other)); !errors.Is(err, errLabUncertain) {
		t.Fatalf("another profile's cleanup after the quarantine: %v", err)
	}

	if f.tunnels.cleanups != 0 || f.backend.deleted != 0 {
		t.Fatal("a quarantined helper removed resources")
	}
}
