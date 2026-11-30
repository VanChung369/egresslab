package helperipc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestProfileRegistryLockConcurrentClaims(t *testing.T) {
	var r profileTunnelRegistry

	labs := []LabInfo{snapshotLabA, snapshotLabB}

	type result struct {
		lab   LabInfo
		state *profileTunnelState
		err   error
	}

	start := make(chan struct{})
	results := make(chan result, len(labs))

	for _, lab := range labs {
		go func(lab LabInfo) {
			<-start

			state, err := r.claimLocked(lab)
			results <- result{lab: lab, state: state, err: err}
		}(lab)
	}

	close(start)

	var winner result
	accepted := 0

	for range labs {
		res := <-results

		if res.err == nil {
			winner = res
			accepted++

			continue
		}

		if !errors.Is(res.err, errTunnelSlotBusy) {
			t.Fatalf("unexpected refusal: %v", res.err)
		}
	}

	if accepted != 1 {
		t.Fatalf("accepted %d attempts", accepted)
	}

	states, err := r.validatedStatesLocked()
	if err != nil || len(states) != 1 || states[0] != winner.state {
		t.Fatalf("inconsistent registry: %v", err)
	}

	if err := r.retireLocked(winner.lab, winner.state); err != nil {
		t.Fatal(err)
	}

	if states, err := r.validatedStatesLocked(); err != nil || len(states) != 0 {
		t.Fatal("retirement left membership behind")
	}
}

func TestProfileRegistryLockConcurrentReaders(t *testing.T) {
	var r profileTunnelRegistry
	var wg sync.WaitGroup

	start := make(chan struct{})

	for range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()
			<-start

			for range 1000 {
				states, err := r.validatedStatesLocked()
				if err != nil || len(states) > 1 {
					t.Errorf("inconsistent membership: %v", err)
					return
				}

				for _, state := range states {
					if state == nil || state.tunnelProfile == "" || state.namespace == "" {
						t.Error("invalid state")
						return
					}
				}

				if state, ok := r.getLocked(snapshotLabA.ProfileID); ok && state.namespace != snapshotLabA.Namespace {
					t.Error("a lookup found another lab's attempt")
					return
				}

				if state, err := r.requireLocked(snapshotLabB); err == nil && state.namespace != snapshotLabB.Namespace {
					t.Error("a required attempt has another namespace")
					return
				}

				if _, err := r.cleanupStateLocked(snapshotLabA); err != nil {
					t.Errorf("cleanup lookup: %v", err)
					return
				}

				_ = r.canClaimLocked()
				_ = r.knownStatesLocked()
			}
		}()
	}

	close(start)

	for i := range 1000 {
		lab := snapshotLabA
		if i%2 == 1 {
			lab = snapshotLabB
		}

		state, err := r.claimLocked(lab)
		if err != nil {
			t.Error(err)
			break
		}

		if err := r.retireLocked(lab, state); err != nil {
			t.Error(err)
			break
		}
	}

	wg.Wait()
}

func TestProfileRegistryLockKnownStates(t *testing.T) {
	var r profileTunnelRegistry

	stateA, err := r.claimLocked(snapshotLabA)
	if err != nil {
		t.Fatal(err)
	}

	stateB := &profileTunnelState{tunnelProfile: snapshotLabA.ProfileID, namespace: snapshotLabA.Namespace}

	r.mu.Lock()
	r.published.Store(&profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{snapshotLabA.ProfileID: stateB}})
	r.mu.Unlock()

	if _, err := r.validatedStatesLocked(); !errors.Is(err, errLabUncertain) {
		t.Fatalf("divergence accepted: %v", err)
	}

	known := r.knownStatesLocked()
	seen := make(map[*profileTunnelState]bool)

	for _, state := range known {
		seen[state] = true
	}

	if len(known) != 2 || !seen[stateA] || !seen[stateB] {
		t.Fatal("containment lost a known attempt")
	}
}

func TestProfileRegistryLockDetachedMembership(t *testing.T) {
	var r profileTunnelRegistry

	state, err := r.claimLocked(snapshotLabA)
	if err != nil {
		t.Fatal(err)
	}

	states, err := r.validatedStatesLocked()
	if err != nil || len(states) != 1 {
		t.Fatal("missing membership")
	}

	states[0] = nil

	if current, err := r.requireLocked(snapshotLabA); err != nil || current != state {
		t.Fatal("the returned list changed the registry")
	}
}

func TestProfileRegistryLockReleasedBeforeTrafficWindow(t *testing.T) {
	f, _, _, lease := newTrafficWindowFixture(t)

	err := f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, func(context.Context) error {
		r := &f.labs.tunnelStates

		if !r.mu.TryLock() {
			t.Error("registry locked during traffic")
			return nil
		}

		r.mu.Unlock()

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProfileRegistryLockReleasedDuringMonitorProbe(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	p := f.labs.tunnelStates.publishedSingle().preparedLease
	p.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	probed := false
	backend.mutate = func(*MultiProbeObservation) {
		probed = true

		r := &f.labs.tunnelStates
		if !r.mu.TryLock() {
			t.Error("registry locked during a monitor probe")
			return
		}

		r.mu.Unlock()
	}

	if err := f.labs.monitorPreparedOnce(context.Background()); err != nil || !probed {
		t.Fatalf("monitor check: probed %v: %v", probed, err)
	}
}
