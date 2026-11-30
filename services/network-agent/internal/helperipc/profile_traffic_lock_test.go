package helperipc

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestProfileTrafficLockBusyProfile(t *testing.T) {
	f, windows, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease

	plane := newPreparedTestPlane(t, p)
	plane.uid = 1001
	state.proxyPlane.Store(plane)

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("profile guard refused")
	}
	defer guard.release()

	health := p.monitor

	run := func(context.Context) error {
		t.Error("a busy profile opened traffic")
		return nil
	}

	if err := f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, run); !errors.Is(err, errLabBusy) {
		t.Fatalf("trusted window: %v", err)
	}

	if err := f.labs.withProfileTrafficWindow(context.Background(), state, plane, 1001, run); !errors.Is(err, errLabBusy) {
		t.Fatalf("keeper window: %v", err)
	}

	if windows.opened != 0 || windows.cleanups != 0 || state.preparedLease != p || p.monitor != health {
		t.Fatal("a busy refusal changed the authorization")
	}

	guard.release()

	other, ok := f.labs.profileOps.tryAcquire(tunnelTestProfile)
	if !ok {
		t.Fatal("other guard refused")
	}
	defer other.release()

	if err := f.labs.withProfileTrafficWindow(context.Background(), state, plane, 1001, func(context.Context) error {
		return nil
	}); err != nil || windows.opened != 1 {
		t.Fatalf("another profile's guard blocked traffic: %v", err)
	}
}

func TestProfileTrafficLockHeldDuringWindow(t *testing.T) {
	for _, keeper := range []bool{false, true} {
		f, windows, _, lease := newTrafficWindowFixture(t)

		state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
		plane := newPreparedTestPlane(t, state.preparedLease)
		plane.uid = 1001
		state.proxyPlane.Store(plane)

		called := false

		run := func(context.Context) error {
			called = true

			if own, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID); ok {
				own.release()
				t.Error("the window did not hold its guard")
			}

			if other, ok := f.labs.profileOps.tryAcquire(tunnelTestProfile); !ok {
				t.Error("the window blocked another guard")
			} else {
				other.release()
			}

			if !f.labs.tunnelStates.mu.TryLock() {
				t.Error("registry locked during the window")
			} else {
				f.labs.tunnelStates.mu.Unlock()
			}

			return nil
		}

		var err error
		if keeper {
			err = f.labs.withProfileTrafficWindow(context.Background(), state, plane, 1001, run)
		} else {
			err = f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, run)
		}

		if err != nil || !called || windows.opened != 1 {
			t.Fatalf("keeper %v: window refused: %v", keeper, err)
		}

		guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
		if !ok {
			t.Fatalf("keeper %v: the window leaked its guard", keeper)
		}

		guard.release()
	}
}

func TestProfileTrafficLockReleasedOnFault(t *testing.T) {
	f, windows, _, lease := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	windows.err = errors.New("synthetic window failure")

	err := f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, func(context.Context) error {
		return nil
	})
	if !errors.Is(err, errLabFaulted) || windows.cleanups != 1 || state.preparedLease != nil {
		t.Fatalf("a window fault was not contained: %v", err)
	}

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("the fault leaked the profile guard")
	}

	guard.release()

	if !f.labs.mu.TryLock() {
		t.Fatal("the fault leaked the lifecycle mutex")
	}

	f.labs.mu.Unlock()
}

func TestProfileTrafficLockRevocationWaits(t *testing.T) {
	f, windows, preparation, _ := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	plane := newPreparedTestPlane(t, state.preparedLease)
	plane.uid = 1001
	state.proxyPlane.Store(plane)

	req := revokeRequest(t, f, preparation)

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("profile guard refused")
	}
	defer guard.release()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	result, err := f.labs.revokeEgressLease(ctx, req, f.verifier, multiProbeTestRuntimeID)
	if !errors.Is(err, errLabBusy) || result.GenerationRetired || windows.cleanups != 0 {
		t.Fatalf("a release bypassed the profile guard: %v", err)
	}

	if plane.ctx.Err() == nil {
		t.Fatal("the release did not preempt its own plane")
	}

	if f.labs.proxyReleases.waiting(*req.Intent) {
		t.Fatal("a timed-out release leaked its barrier")
	}

	guard.release()

	if result, err := runRevokeLease(f, req); err != nil || !result.GenerationRetired || windows.cleanups != 1 {
		t.Fatalf("release after the guard ended: %v", err)
	}
}

func TestProfileTrafficLockUncheckedReleaseWaitsForTheGuard(t *testing.T) {
	f, windows, preparation, _ := newTrafficWindowFixture(t)

	req := revokeRequest(t, f, preparation)
	other := *req.Intent
	other.ReservationID = isolationReservationB
	req.Intent = &other

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("profile guard refused")
	}
	defer guard.release()

	if _, err := runRevokeLease(f, req); !errors.Is(err, errLabBusy) || windows.cleanups != 0 ||
		f.labs.proxyReleases.waiting(other) {
		t.Fatalf("an unchecked release went past the profile guard: %v", err)
	}
}
