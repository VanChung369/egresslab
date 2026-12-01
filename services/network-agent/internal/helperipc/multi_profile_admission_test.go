package helperipc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func TestMultiProfileConcurrentWindowsAndRelease(t *testing.T) {
	f, backend, a, b := newTwoAdmittedProfiles(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

	var wg sync.WaitGroup

	defer func() {
		cancel()
		wg.Wait()
	}()

	entered := make(chan string, 2)
	finishA, finishB := make(chan struct{}), make(chan struct{})
	doneA, doneB := make(chan error, 1), make(chan error, 1)

	start := func(lease isolationLease, finish chan struct{}, done chan error) {
		wg.Add(1)

		go func() {
			defer wg.Done()

			done <- f.labs.WithPreparedTrafficWindow(ctx, lease.info.ReservationID, 1001, func(windowCtx context.Context) error {
				entered <- lease.info.ProfileID

				select {
				case <-finish:
					return nil
				case <-windowCtx.Done():
					return windowCtx.Err()
				}
			})
		}()
	}

	start(a, finishA, doneA)
	start(b, finishB, doneB)

	seen := make(map[string]bool)

	for range 2 {
		select {
		case profile := <-entered:
			seen[profile] = true
		case err := <-doneA:
			t.Fatalf("A ended early: %v", err)
		case err := <-doneB:
			t.Fatalf("B ended early: %v", err)
		case <-ctx.Done():
			t.Fatal("the traffic windows did not overlap")
		}
	}

	if !seen[a.info.ProfileID] || !seen[b.info.ProfileID] {
		t.Fatal("an independent window is missing")
	}

	close(finishA)

	if err := <-doneA; err != nil {
		t.Fatal(err)
	}

	result, err := f.labs.revokeEgressLease(ctx, revokeRequest(t, f, a.preparation), f.verifier, multiProbeTestRuntimeID)
	if err != nil || !result.GenerationRetired {
		t.Fatalf("A's release beside B: %v", err)
	}

	select {
	case err := <-doneB:
		t.Fatalf("A interrupted B: %v", err)
	default:
	}

	close(finishB)

	if err := <-doneB; err != nil {
		t.Fatal(err)
	}

	wg.Wait()

	ka, kb := backend.byNamespace[a.info.Namespace], backend.byNamespace[b.info.Namespace]

	if ka.cleanups != 1 || ka.generation != "" || kb.cleanups != 0 || kb.generation != ipcGenerationB {
		t.Fatal("cross-profile cleanup")
	}

	if f.labs.tunnelStates.lookupPublished(b.info.ProfileID) != b.state || b.state.preparedLease == nil {
		t.Fatal("B lost its authorization")
	}

	if record := f.labs.candidateRetirementSnapshot(b.info.ReservationNonce); record == nil || record.retired {
		t.Fatal("A retired B's reservation")
	}
}

// A helper-wide block cancels both profiles' planes, but retires nothing and drops no lease.
func TestMultiProfileGlobalBlockClosesPlanes(t *testing.T) {
	f, _, a, b := newTwoAdmittedProfiles(t)

	planeA := newPreparedTestPlane(t, a.state.preparedLease)
	planeB := newPreparedTestPlane(t, b.state.preparedLease)
	a.state.proxyPlane.Store(planeA)
	b.state.proxyPlane.Store(planeB)

	release, ok := f.labs.tryLockProfileOperationMode(a.info.ProfileID, profileOperationLease)
	if !ok {
		t.Fatal("A's lock refused")
	}

	f.labs.blockNewAuthorizationLocked()
	release()

	if planeA.ctx.Err() == nil || planeB.ctx.Err() == nil {
		t.Fatal("a plane survived the block")
	}

	if f.labs.safety.allowsAuthorization() {
		t.Fatal("authorization still allowed")
	}

	for _, lease := range []isolationLease{a, b} {
		if record := f.labs.candidateRetirementSnapshot(lease.info.ReservationNonce); record == nil || record.retired {
			t.Fatal("a closed plane became a retirement proof")
		}

		if lease.state.preparedLease == nil {
			t.Fatal("the block dropped a lease")
		}
	}
}

// A namespace the backend returns twice is contained, never removed: it may be another profile's.
func TestCreateRefusesDuplicateNamespace(t *testing.T) {
	f := newTunnelFixture(t)
	f.labs.tunnelStates.maxSlots = 2

	f.backend.created = 0

	_, err := f.execute(f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: tunnelTestProfile}))
	if !errors.Is(err, errLabUncertain) {
		t.Fatalf("a duplicate namespace was accepted: %v", err)
	}

	if f.backend.deleted != 0 || !f.labs.safety.hasLostOwnership() {
		t.Fatal("a duplicate namespace was removed, or not contained")
	}

	if _, exists := f.labs.labs.get(tunnelTestProfile); exists {
		t.Fatal("a lab was recorded on another profile's namespace")
	}
}

// The monitor's overlay ends with a helper-wide block, even while its plane still streams.
func TestMonitorOverlayEndsOnGlobalBlock(t *testing.T) {
	f, _, _, _ := newTrafficWindowFixture(t)
	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	p := state.preparedLease

	plane := newPreparedTestPlane(t, p)
	plane.uid = 1001
	plane.streams = map[*proxyStreamState]struct{}{{}: {}}
	state.proxyPlane.Store(plane)

	overlay, ok := f.labs.monitorOverlayLocked(state, p, time.Now())
	if !ok || !overlay.Alive() {
		t.Fatal("no overlay for a streaming plane")
	}

	f.labs.safety.blockNewCreation()

	if overlay.Alive() {
		t.Fatal("the overlay outlived a helper-wide block")
	}
}

// Both helper-wide blocks in production close every profile's plane: a failed namespace creation, and
// a lease that is not its attempt's. Neither drops another profile's lease.
func TestHelperBlocksClosePlanes(t *testing.T) {
	for _, mode := range []string{"failed create", "lease mismatch"} {
		t.Run(mode, func(t *testing.T) {
			f, _, a, b := newTwoAdmittedProfiles(t)

			planeB := newPreparedTestPlane(t, b.state.preparedLease)
			b.state.proxyPlane.Store(planeB)

			switch mode {
			case "failed create":
				f.labs.tunnelStates.maxSlots = 3
				f.backend.createErr = errors.New("netns add failed")

				create := f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: "profile_00000000000000ee"})
				if _, err := f.execute(create); !errors.Is(err, errLabUncertain) {
					t.Fatalf("failed create: %v", err)
				}
			case "lease mismatch":
				a.state.candidateGeneration = ipcGenerationB

				err := f.labs.WithPreparedTrafficWindow(context.Background(), a.info.ReservationID, 1001,
					func(context.Context) error { return nil })
				if !errors.Is(err, errLabUncertain) {
					t.Fatalf("mismatched lease: %v", err)
				}
			}

			if planeB.ctx.Err() == nil || f.labs.safety.allowsAuthorization() {
				t.Fatal("another profile's plane survived a helper-wide block")
			}

			if b.state.preparedLease == nil {
				t.Fatal("the block dropped another profile's lease")
			}
		})
	}
}
