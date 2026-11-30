package helperipc

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestProfileRegistryRetirementRequiresInvalidation(t *testing.T) {
	for name, authorize := range map[string]func(*profileTunnelState){
		"evidence":  func(s *profileTunnelState) { s.verifiedEvidence = &verifiedMultiProbeEvidence{} },
		"candidate": func(s *profileTunnelState) { s.localCandidate = &localEgressCandidate{} },
		"lease":     func(s *profileTunnelState) { s.preparedLease = &preparedEgressLease{} },
	} {
		t.Run(name, func(t *testing.T) {
			l := &LabLifecycle{}
			r := &l.tunnelStates

			l.mu.Lock()
			defer l.mu.Unlock()

			state, err := r.claimLocked(snapshotLabA)
			if err != nil {
				t.Fatal(err)
			}

			state.candidateGeneration = ipcGenerationA
			authorize(state)
			published := r.published.Load()

			if err := r.retireLocked(snapshotLabA, state); !errors.Is(err, errLabUncertain) {
				t.Fatalf("an attempt with live authorization retired: %v", err)
			}

			if r.byProfile[snapshotLabA.ProfileID] != state || r.published.Load() != published {
				t.Fatal("a refused retirement changed the registry")
			}

			state.invalidateAuthorizationLocked()

			if err := r.retireLocked(snapshotLabA, state); err != nil {
				t.Fatal(err)
			}

			if len(r.byProfile) != 0 || r.published.Load() != nil || state.candidateGeneration != ipcGenerationA {
				t.Fatal("retirement kept the attempt or dropped its generation")
			}
		})
	}
}

// A check holding an older attempt of the same profile and namespace leaves the registered one alone.
func TestProfileMonitorRejectsRetiredAttempt(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	if state == nil || state.preparedLease == nil {
		t.Fatal("missing prepared state")
	}

	p := state.preparedLease
	p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	stale := &profileTunnelState{
		tunnelProfile:       state.tunnelProfile,
		namespace:           state.namespace,
		candidateGeneration: state.candidateGeneration,
		preparedLease:       p,
	}

	before := p.monitor
	calls := backend.calls

	f.labs.mu.Lock()
	renewed, err := f.labs.monitorProfilePreparedLocked(context.Background(), stale)
	f.labs.mu.Unlock()

	if err != nil || renewed != nil || backend.calls != calls || backend.cleanups != 0 || p.monitor != before ||
		f.labs.safety.creationBlocked() {
		t.Fatalf("an older attempt's check touched the registered one: %v", err)
	}

	if err := f.labs.monitorPreparedOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	if backend.calls != calls+1 || !p.monitor.checkedAt.After(before.checkedAt) {
		t.Fatal("the registered attempt was not checked")
	}
}

func TestProfileRegistryEmptyHasNoAuthorization(t *testing.T) {
	f, _, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	if state == nil || state.preparedLease == nil {
		t.Fatal("missing prepared state")
	}

	if _, err := f.execute(existingLabRequest(OpDisconnect, f.lab)); err != nil {
		t.Fatal(err)
	}

	r := &f.labs.tunnelStates

	if len(r.byProfile) != 0 || r.published.Load() != nil || r.lookupPublished(f.lab.ProfileID) != nil {
		t.Fatal("an empty registry kept a state")
	}

	if state.preparedLease != nil || state.localCandidate != nil || state.verifiedEvidence != nil ||
		state.proxyPlane.Load() != nil {
		t.Fatal("the retired attempt kept its authorization")
	}

	f.labs.mu.Lock()
	err := r.validateLocked()
	f.labs.mu.Unlock()

	if err != nil {
		t.Fatalf("an empty registry is inconsistent: %v", err)
	}
}

// While the lifecycle has one tunnel slot, a second registered attempt makes the registry
// inconsistent, even when it is published.
func TestProfileRegistryRefusesASecondAttempt(t *testing.T) {
	l := &LabLifecycle{}
	r := &l.tunnelStates

	l.mu.Lock()
	defer l.mu.Unlock()

	stateA, err := r.claimLocked(snapshotLabA)
	if err != nil {
		t.Fatal(err)
	}

	r.mu.Lock()
	r.byProfile[snapshotLabB.ProfileID] = &profileTunnelState{
		tunnelProfile: snapshotLabB.ProfileID,
		namespace:     snapshotLabB.Namespace,
	}
	r.publishLocked()
	r.mu.Unlock()
	published := r.published.Load()

	if err := r.validateLocked(); !errors.Is(err, errLabUncertain) {
		t.Fatalf("two attempts accepted: %v", err)
	}

	if _, err := r.requireLocked(snapshotLabA); !errors.Is(err, errLabUncertain) {
		t.Fatalf("an attempt required beside another: %v", err)
	}

	if got, err := r.cleanupStateLocked(snapshotLabA); !errors.Is(err, errLabUncertain) || got != nil {
		t.Fatalf("an attempt cleaned up beside another: %v", err)
	}

	if err := r.retireLocked(snapshotLabA, stateA); !errors.Is(err, errLabUncertain) ||
		r.byProfile[snapshotLabA.ProfileID] != stateA || r.published.Load() != published {
		t.Fatalf("an attempt retired beside another: %v", err)
	}
}

// A monitor pass contains a diverged publication even when no attempt holds a lease.
func TestProfileMonitorContainsDivergenceWithoutLease(t *testing.T) {
	f := newTunnelFixture(t)

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	r := &f.labs.tunnelStates
	r.published.Store(&profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{
		f.lab.ProfileID: {tunnelProfile: f.lab.ProfileID, namespace: f.lab.Namespace},
	}})

	if err := f.labs.monitorPreparedOnce(context.Background()); !errors.Is(err, errLabUncertain) ||
		!f.labs.safety.creationBlocked() || f.labs.labs.peek(f.lab.ProfileID).State != LabFaulted {
		t.Fatalf("a diverged registry was not contained: %v", err)
	}
}

// Both window entry points contain a diverged publication before opening anything.
func TestProfileTrafficWindowContainsDivergence(t *testing.T) {
	for _, keeper := range []bool{true, false} {
		f, windows, _, result := newTrafficWindowFixture(t)

		state := f.labs.tunnelStates.publishedSingle()
		plane := newPreparedTestPlane(t, state.preparedLease)
		plane.uid = 1001
		state.proxyPlane.Store(plane)

		f.labs.tunnelStates.published.Store(&profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{
			f.lab.ProfileID: {tunnelProfile: f.lab.ProfileID, namespace: f.lab.Namespace},
		}})

		called := false
		run := func(context.Context) error {
			called = true
			return nil
		}

		var err error
		if keeper {
			err = f.labs.withProfileTrafficWindow(context.Background(), state, plane, 1001, run)
		} else {
			err = f.labs.WithPreparedTrafficWindow(context.Background(), result.ReservationID, 1001, run)
		}

		if !errors.Is(err, errLabUncertain) || called || windows.opened != 0 || !f.labs.safety.creationBlocked() ||
			state.preparedLease != nil || state.proxyPlane.Load() != nil {
			t.Fatalf("keeper %v: a diverged registry opened a window: %v", keeper, err)
		}
	}
}

// A keeper whose attempt has no lease left still has a diverged copy contained, not just refused.
func TestProfileTrafficWindowContainsDivergenceWithoutLease(t *testing.T) {
	f, windows, _, _ := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	plane := newPreparedTestPlane(t, state.preparedLease)
	plane.uid = 1001
	state.preparedLease = nil

	f.labs.tunnelStates.published.Store(&profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{
		f.lab.ProfileID: {tunnelProfile: f.lab.ProfileID, namespace: f.lab.Namespace},
	}})

	called := false
	err := f.labs.withProfileTrafficWindow(context.Background(), state, plane, 1001, func(context.Context) error {
		called = true
		return nil
	})

	if !errors.Is(err, errLabUncertain) || called || windows.opened != 0 || !f.labs.safety.creationBlocked() {
		t.Fatalf("a diverged registry was only refused: %v", err)
	}
}
