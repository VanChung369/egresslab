package helperipc

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A keeper of an older attempt, even one with the same identifiers, opens nothing and faults nothing.
func TestProfileTrafficWindowRejectsStaleState(t *testing.T) {
	f, windows, _, _ := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	p := state.preparedLease
	stale := &profileTunnelState{tunnelProfile: state.tunnelProfile, namespace: state.namespace,
		candidateGeneration: state.candidateGeneration}

	plane := newPreparedTestPlane(t, p)
	plane.uid = 1001
	state.proxyPlane.Store(plane)

	called := false
	err := f.labs.withProfileTrafficWindow(context.Background(), stale, plane, 1001, func(context.Context) error {
		called = true
		return nil
	})

	if !errors.Is(err, errLabAuthorization) || called || windows.opened != 0 || windows.cleanups != 0 {
		t.Fatalf("an older attempt reached the gate: %v", err)
	}

	if state.preparedLease != p || f.labs.tunnelStates.publishedSingle() != state {
		t.Fatal("an older attempt changed the current one")
	}
}

func TestProfileTrafficWindowRejectsStalePlane(t *testing.T) {
	f, windows, _, _ := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	p := state.preparedLease

	oldPlane, newPlane := newPreparedTestPlane(t, p), newPreparedTestPlane(t, p)
	oldPlane.uid, newPlane.uid = 1001, 1001
	state.proxyPlane.Store(newPlane)

	err := f.labs.withProfileTrafficWindow(context.Background(), state, oldPlane, 1001, func(context.Context) error {
		t.Fatal("an old plane opened a window")
		return nil
	})

	if !errors.Is(err, errLabAuthorization) || windows.opened != 0 || windows.cleanups != 0 {
		t.Fatalf("an old plane: %v", err)
	}

	if newPlane.ctx.Err() != nil || state.proxyPlane.Load() != newPlane {
		t.Fatal("an old plane affected the new one")
	}

	if err := f.labs.withProfileTrafficWindow(context.Background(), state, newPlane, 1001, func(context.Context) error {
		return nil
	}); err != nil || windows.opened != 1 {
		t.Fatalf("the current plane refused: %v", err)
	}

	// The current plane, but for another UID, then once cancelled.
	for _, c := range []struct {
		name string
		uid  uint32
	}{{"another UID", 1002}, {"cancelled", 1001}} {
		name, uid := c.name, c.uid
		if name == "cancelled" {
			newPlane.cancel()
		}

		if err := f.labs.withProfileTrafficWindow(context.Background(), state, newPlane, uid, func(context.Context) error {
			t.Fatalf("%s: a window opened", name)
			return nil
		}); !errors.Is(err, errLabAuthorization) || windows.opened != 1 || windows.cleanups != 0 {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestProfileTrafficWindowRejectsWrongGeneration(t *testing.T) {
	f, windows, _, _ := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	p := state.preparedLease

	plane := newPreparedTestPlane(t, p)
	plane.uid = 1001
	plane.revocationIntent.TunnelGeneration = ipcGenerationB
	state.proxyPlane.Store(plane)

	err := f.labs.withProfileTrafficWindow(context.Background(), state, plane, 1001, func(context.Context) error {
		t.Fatal("a plane of another generation opened a window")
		return nil
	})

	if !errors.Is(err, errLabAuthorization) || windows.opened != 0 || windows.cleanups != 0 || state.preparedLease != p {
		t.Fatalf("a plane of another generation: %v", err)
	}
}

// Inconsistent ownership found by the monitor is contained: no probe, no cleanup, no retirement
// proof, and the lab stays for recovery.
func TestProfileMonitorContainsOwnershipMismatch(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	state := f.labs.tunnelStates.publishedSingle()
	state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	plane := newPreparedTestPlane(t, state.preparedLease)
	state.proxyPlane.Store(plane)
	state.namespace += "-wrong"

	calls := backend.calls

	if err := f.labs.monitorPreparedOnce(context.Background()); !errors.Is(err, errLabUncertain) ||
		backend.calls != calls || backend.cleanups != 0 {
		t.Fatalf("the monitor acted on inconsistent ownership: %v", err)
	}

	if !f.labs.safety.creationBlocked() || !f.labs.safety.isContained(f.lab.ProfileID) || state.preparedLease != nil || plane.ctx.Err() == nil {
		t.Fatal("inconsistent ownership not contained")
	}

	if record := f.labs.candidateRetirements[preparation.Intent.ReservationNonce]; record == nil || record.retired {
		t.Fatal("inconsistent ownership produced retirement proof")
	}

	if _, err := f.execute(existingLabRequest(OpDeleteLab, f.lab)); !errors.Is(err, errLabUncertain) {
		t.Fatalf("a contained lab was deleted: %v", err)
	}
}

func TestProfileTrafficWindowContainsOwnershipMismatch(t *testing.T) {
	f, windows, _, result := newTrafficWindowFixture(t)

	state := f.labs.tunnelStates.publishedSingle()
	state.namespace += "-wrong"

	err := f.labs.WithPreparedTrafficWindow(context.Background(), result.ReservationID, 1001, func(context.Context) error {
		t.Fatal("a window opened on inconsistent ownership")
		return nil
	})

	if !errors.Is(err, errLabUncertain) || windows.opened != 0 || windows.cleanups != 0 ||
		!f.labs.safety.isContained(f.lab.ProfileID) || state.preparedLease != nil {
		t.Fatalf("the gate on inconsistent ownership: %v", err)
	}
}

// A lease that is not its attempt's, under a consistent registry, loses its authorization, but
// nothing is contained: the release still retires the generation and frees the address.
func TestProfileMonitorRefusesALeaseMismatch(t *testing.T) {
	for _, mode := range []string{"lease namespace", "lease generation"} {
		t.Run(mode, func(t *testing.T) {
			f, backend, preparation := newPreparedLeaseFixture(t)

			if _, err := runPrepareLease(f, preparation); err != nil {
				t.Fatal(err)
			}

			state := f.labs.tunnelStates.publishedSingle()
			p := state.preparedLease
			p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

			plane := newPreparedTestPlane(t, p)
			state.proxyPlane.Store(plane)

			switch mode {
			case "lease namespace":
				p.info.Namespace += "-wrong"
			case "lease generation":
				p.info.TunnelGeneration = ipcGenerationB
			}

			calls := backend.calls

			if err := f.labs.monitorPreparedOnce(context.Background()); !errors.Is(err, errLabUncertain) ||
				backend.calls != calls || backend.cleanups != 0 {
				t.Fatalf("the monitor on a mismatched lease: %v", err)
			}

			if !f.labs.safety.creationBlocked() || f.labs.safety.containedCountForTest() != 0 || state.preparedLease != nil || plane.ctx.Err() == nil {
				t.Fatal("a mismatched lease kept its authorization, or the lab was contained")
			}

			result, err := runRevokeLease(f, revokeRequest(t, f, preparation))
			if err != nil || !result.GenerationRetired || backend.cleanups != 1 {
				t.Fatalf("the release after a mismatched lease: %v", err)
			}
		})
	}
}
