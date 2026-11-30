package helperipc

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	snapshotLabA = LabInfo{ProfileID: lifecycleProfile, Namespace: "egresslab-lab-0000000000000001", State: LabSealed}
	snapshotLabB = LabInfo{ProfileID: tunnelTestProfile, Namespace: "egresslab-lab-0000000000000002", State: LabSealed}
)

func TestProfileSnapshotMembership(t *testing.T) {
	l := &LabLifecycle{}
	r := &l.tunnelStates

	l.mu.Lock()
	defer l.mu.Unlock()

	stateA, err := r.claimLocked(snapshotLabA)
	if err != nil {
		t.Fatal(err)
	}

	old := r.published.Load()
	if old == nil || old.byProfile[snapshotLabA.ProfileID] != stateA || r.lookupPublished(snapshotLabB.ProfileID) != nil {
		t.Fatal("A was not published alone")
	}

	// The published map is a copy: a later write to the registry's own map does not reach it.
	r.byProfile[snapshotLabB.ProfileID] = &profileTunnelState{tunnelProfile: snapshotLabB.ProfileID}
	if len(old.byProfile) != 1 {
		t.Fatal("the registry's map was published itself")
	}
	delete(r.byProfile, snapshotLabB.ProfileID)

	if _, err := r.claimLocked(snapshotLabB); !errors.Is(err, errTunnelSlotBusy) {
		t.Fatalf("second claim: %v", err)
	}

	if err := r.retireLocked(snapshotLabA, stateA); err != nil {
		t.Fatal(err)
	}

	if r.published.Load() != nil || r.lookupPublished(snapshotLabA.ProfileID) != nil || r.publishedPlane() != nil {
		t.Fatal("the retired state is still published")
	}

	// A snapshot already read stays as it was.
	if old.byProfile[snapshotLabA.ProfileID] != stateA {
		t.Fatal("the retirement changed an old snapshot")
	}

	stateB, err := r.claimLocked(snapshotLabB)
	if err != nil {
		t.Fatal(err)
	}

	current := r.published.Load()
	if current == nil || current == old || current.byProfile[snapshotLabB.ProfileID] != stateB ||
		current.byProfile[snapshotLabA.ProfileID] != nil || old.byProfile[snapshotLabB.ProfileID] != nil {
		t.Fatal("B was not published on its own")
	}
}

func TestProfileSnapshotDetectsDivergence(t *testing.T) {
	l := &LabLifecycle{}
	r := &l.tunnelStates

	l.mu.Lock()
	defer l.mu.Unlock()

	state, err := r.claimLocked(snapshotLabA)
	if err != nil {
		t.Fatal(err)
	}

	// Only the registry's map loses the state.
	delete(r.byProfile, snapshotLabA.ProfileID)

	if _, err := r.singleStateLocked(); !errors.Is(err, errLabUncertain) {
		t.Fatalf("missing ownership accepted: %v", err)
	}

	if err := r.canClaimLocked(); !errors.Is(err, errLabUncertain) {
		t.Fatalf("claim beside an inconsistent publication: %v", err)
	}

	r.byProfile[snapshotLabA.ProfileID] = state

	// Another state published under the same profile.
	r.published.Store(&profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{
		snapshotLabA.ProfileID: {tunnelProfile: snapshotLabA.ProfileID, namespace: snapshotLabA.Namespace},
	}})

	if _, err := r.requireLocked(snapshotLabA); !errors.Is(err, errLabUncertain) {
		t.Fatalf("another published state accepted: %v", err)
	}

	// Only the publication is lost.
	r.published.Store(nil)

	if _, err := r.requireLocked(snapshotLabA); !errors.Is(err, errLabUncertain) {
		t.Fatalf("missing publication accepted: %v", err)
	}

	if err := r.retireLocked(snapshotLabA, state); !errors.Is(err, errLabUncertain) || r.byProfile[snapshotLabA.ProfileID] != state {
		t.Fatalf("inconsistent retirement accepted: %v", err)
	}

	// An empty map is published as nil: a claim beside an empty copy is refused, and leaves it.
	delete(r.byProfile, snapshotLabA.ProfileID)
	empty := &profileTunnelSnapshot{byProfile: map[string]*profileTunnelState{}}
	r.published.Store(empty)

	if _, err := r.claimLocked(snapshotLabB); !errors.Is(err, errLabUncertain) || r.published.Load() != empty || len(r.byProfile) != 0 {
		t.Fatalf("a claim beside an empty publication: %v", err)
	}
}

// The locked lookups accept only exactly the lab's registered attempt.
func TestProfileRegistryRefusesWrongState(t *testing.T) {
	l := &LabLifecycle{}
	r := &l.tunnelStates

	l.mu.Lock()
	defer l.mu.Unlock()

	state, err := r.claimLocked(snapshotLabA)
	if err != nil {
		t.Fatal(err)
	}

	published := r.published.Load()
	kept := func() bool { return r.byProfile[snapshotLabA.ProfileID] == state && r.published.Load() == published }

	// An older attempt of the same lab, and the current one with its plane, are not retired.
	stale := &profileTunnelState{tunnelProfile: snapshotLabA.ProfileID, namespace: snapshotLabA.Namespace}
	if err := r.retireLocked(snapshotLabA, stale); !errors.Is(err, errLabUncertain) || !kept() {
		t.Fatalf("an older attempt retired: %v", err)
	}

	plane := newProxyPlane(context.Background(), snapshotLabA.ProfileID, testLeaseReservation)
	state.proxyPlane.Store(plane)

	if err := r.retireLocked(snapshotLabA, state); !errors.Is(err, errLabUncertain) || !kept() {
		t.Fatalf("an attempt with a plane retired: %v", err)
	}

	state.proxyPlane.Store(nil)
	plane.close(errLabAuthorization)

	// A lab of the same profile in another namespace, or of another profile in this namespace.
	for _, lab := range []LabInfo{
		{ProfileID: snapshotLabA.ProfileID, Namespace: snapshotLabB.Namespace, State: LabSealed},
		{ProfileID: snapshotLabB.ProfileID, Namespace: snapshotLabA.Namespace, State: LabSealed},
	} {
		if _, err := r.requireLocked(lab); !errors.Is(err, errLabUncertain) {
			t.Errorf("%+v required: %v", lab, err)
		}

		if got, err := r.cleanupStateLocked(lab); !errors.Is(err, errLabUncertain) || got != nil {
			t.Errorf("%+v cleaned up beside the attempt: %v", lab, err)
		}
	}

	// A state naming another profile than its key.
	state.tunnelProfile, state.namespace = snapshotLabB.ProfileID, snapshotLabB.Namespace

	if _, err := r.singleStateLocked(); !errors.Is(err, errLabUncertain) {
		t.Fatalf("a state under another key accepted: %v", err)
	}

	if _, err := r.requireLocked(snapshotLabB); !errors.Is(err, errLabUncertain) {
		t.Fatalf("a state under another key required: %v", err)
	}
}

// Readers without the lock, under the race detector, while one writer claims, publishes a plane,
// withdraws it and retires.
func TestProfileSnapshotConcurrentReaders(t *testing.T) {
	l := &LabLifecycle{}
	r := &l.tunnelStates
	labs := []LabInfo{snapshotLabA, snapshotLabB}

	stop := make(chan struct{})
	var readers sync.WaitGroup
	var seen atomic.Int64

	for range 8 {
		readers.Add(1)

		go func() {
			defer readers.Done()

			for {
				select {
				case <-stop:
					return
				default:
				}

				snapshot := r.published.Load()
				if snapshot == nil {
					continue
				}

				if len(snapshot.byProfile) != 1 {
					t.Error("partial snapshot")
					return
				}

				for profileID, state := range snapshot.byProfile {
					if state == nil || profileID != snapshotLabA.ProfileID && profileID != snapshotLabB.ProfileID {
						t.Error("invalid published state")
						return
					}

					if plane := state.proxyPlane.Load(); plane != nil && plane.profileID != profileID {
						t.Error("a plane of another profile")
						return
					}

					seen.Add(1)
				}
			}
		}()
	}

	defer func() {
		close(stop)
		readers.Wait()
	}()

	deadline := time.Now().Add(10 * time.Second)

	for i := 0; i < 1000 || seen.Load() == 0; i++ {
		if time.Now().After(deadline) {
			t.Fatal("no reader saw a published state")
		}

		lab := labs[i%len(labs)]

		func() {
			l.mu.Lock()
			defer l.mu.Unlock()

			state, err := r.claimLocked(lab)
			if err != nil {
				t.Fatal(err)
			}

			snapshot := r.published.Load()
			if r.lookupPublished(lab.ProfileID) != state {
				t.Fatal("wrong published lookup")
			}

			plane := newProxyPlane(context.Background(), lab.ProfileID, testLeaseReservation)
			state.proxyPlane.Store(plane)
			state.proxyPlane.Store(nil)
			plane.close(errLabAuthorization)

			if err := r.retireLocked(lab, state); err != nil {
				t.Fatal(err)
			}

			if snapshot.byProfile[lab.ProfileID] != state {
				t.Fatal("an old snapshot changed")
			}
		}()
	}
}
