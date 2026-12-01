package helperipc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestSharedTrafficWindowBesideReader(t *testing.T) {
	f, windows, _, lease := newTrafficWindowFixture(t)

	release, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
	if !ok {
		t.Fatal("foreign reader refused")
	}
	defer release()

	called := false

	err := f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, func(ctx context.Context) error {
		called = true

		if labs, err := f.labs.snapshot(); err != nil || len(labs) != 1 {
			t.Errorf("settled snapshot unavailable: %v", err)
		}

		return nil
	})

	if err != nil || !called || windows.opened != 1 {
		t.Fatalf("a foreign reader blocked traffic: %v", err)
	}
}

func TestSharedTrafficWindowContainment(t *testing.T) {
	f, windows, preparation, lease := newTrafficWindowFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	windows.window = 4 * time.Second

	entered := make(chan struct{})
	done := make(chan error, 1)

	go func() {
		done <- f.labs.WithPreparedTrafficWindow(ctx, lease.ReservationID, 1001, func(windowCtx context.Context) error {
			close(entered)

			<-windowCtx.Done()

			return windowCtx.Err()
		})
	}()

	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("window refused: %v", err)
	case <-ctx.Done():
		t.Fatal("window did not open")
	}

	release, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
	if !ok {
		t.Fatal("a foreign reader was blocked by traffic")
	}

	err := f.labs.requestOwnershipContainmentLocked()

	release()

	if !errors.Is(err, errLabUncertain) {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if !errors.Is(err, errLabUncertain) {
			t.Fatalf("window containment: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("containment did not cancel the window")
	}

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	if state == nil || state.preparedLease != nil || f.labs.safety.hasPendingContainment() {
		t.Fatal("incorrect containment finalization")
	}

	if windows.cleanups != 0 {
		t.Fatal("containment removed uncertain resources")
	}

	if record := f.labs.candidateRetirementSnapshot(preparation.Intent.ReservationNonce); record == nil || record.retired {
		t.Fatal("containment produced retirement proof")
	}
}

func TestTrafficSafetyRegistration(t *testing.T) {
	t.Run("released", func(t *testing.T) {
		var safety lifecycleSafety

		ctx, release, err := safety.registerTrafficWindow(context.Background())
		if err != nil || ctx.Err() != nil {
			t.Fatalf("registration: %v", err)
		}

		release()

		if len(safety.activeWindows) != 0 || ctx.Err() == nil {
			t.Fatal("a released window stayed registered or running")
		}
	})

	for _, mode := range []string{"shutdown", "containment"} {
		t.Run(mode, func(t *testing.T) {
			var safety lifecycleSafety

			ctx, release, err := safety.registerTrafficWindow(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer release()

			switch mode {
			case "shutdown":
				safety.beginShutdown()
			case "containment":
				safety.beginOwnershipContainment()
			}

			if ctx.Err() == nil {
				t.Fatal("active window not cancelled")
			}

			if _, nextRelease, err := safety.registerTrafficWindow(context.Background()); nextRelease != nil ||
				!errors.Is(err, errLabAuthorization) {
				t.Fatalf("unsafe registration: %v", err)
			}

			release()
			release()

			if len(safety.activeWindows) != 0 {
				t.Fatal("traffic registration leaked")
			}
		})
	}
}

func TestSharedContainmentWaitsForReaders(t *testing.T) {
	for _, mode := range []string{"registry divergence", "keeper window divergence", "missing lab",
		"fault with an untrusted registry"} {
		t.Run(mode, func(t *testing.T) {
			f, windows, _, lease := newTrafficWindowFixture(t)
			state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
			p := state.preparedLease

			reader, ok := f.labs.tryLockProfileOperationMode(tunnelTestProfile, profileOperationMetadata)
			if !ok {
				t.Fatal("foreign reader refused")
			}

			var once sync.Once

			release := func() { once.Do(reader) }
			defer release()

			run := func(context.Context) error { return nil }
			opened := 0

			switch mode {
			case "registry divergence", "keeper window divergence":
				f.labs.tunnelStates.dropForTest(f.lab.ProfileID)
			case "missing lab":
				f.labs.labs.remove(f.lab.ProfileID)
			case "fault with an untrusted registry":
				windows.inWindow = func() { f.labs.tunnelStates.dropForTest(f.lab.ProfileID) }
				run = func(context.Context) error { return errors.New("stream failure") }
				opened = 1
			}

			var err error

			if mode == "keeper window divergence" {
				plane := newPreparedTestPlane(t, p)
				plane.uid = 1001
				state.proxyPlane.Store(plane)

				err = f.labs.withProfileTrafficWindow(context.Background(), state, plane, 1001, run)
			} else {
				err = f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001, run)
			}

			if !errors.Is(err, errLabUncertain) || windows.opened != opened || windows.cleanups != 0 {
				t.Fatalf("window beside an untrusted registry: %v", err)
			}

			if !f.labs.safety.hasPendingContainment() || state.preparedLease != p {
				t.Fatal("a shared caller finalized under a foreign reader")
			}

			release()

			if f.labs.safety.hasPendingContainment() || state.preparedLease != nil {
				t.Fatal("the last reader did not finalize")
			}
		})
	}
}

func TestCloseFinalizesOwnershipFailure(t *testing.T) {
	f := newTunnelFixture(t)

	if _, err := f.execute(f.connectRequest()); err != nil {
		t.Fatal(err)
	}

	f.labs.tunnelStates.dropForTest(f.lab.ProfileID)

	if err := f.labs.Close(); !errors.Is(err, errLabUncertain) {
		t.Fatalf("shutdown with an inconsistent registry: %v", err)
	}

	if f.labs.safety.hasPendingContainment() || !f.labs.safety.hasLostOwnership() || f.tunnels.cleanups != 0 {
		t.Fatal("shutdown left its ownership failure unfinalized, or cleaned up")
	}
}

type containingGenerationBackend struct {
	*fakeGenerationProbeBackend

	contain func()
	skip    int // generation reads before the one that contains
}

func (b *containingGenerationBackend) CurrentTunnelGeneration(namespace string) (string, error) {
	if b.skip > 0 {
		b.skip--
	} else if b.contain != nil {
		b.contain()
		b.contain = nil
	}

	return b.fakeGenerationProbeBackend.CurrentTunnelGeneration(namespace)
}

// Another profile's containment, begun after the cleanup's first check, still stops it before the
// kernel.
func TestCleanupStopsAtContainment(t *testing.T) {
	f, backend, preparation := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, preparation); err != nil {
		t.Fatal(err)
	}

	f.labs.generationProbes = &containingGenerationBackend{
		fakeGenerationProbeBackend: backend,
		contain:                    f.labs.safety.beginOwnershipContainment,
	}

	if _, err := f.execute(existingLabRequest(OpDeleteLab, f.lab)); !errors.Is(err, errLabUncertain) {
		t.Fatalf("delete beside a containment: %v", err)
	}

	if backend.cleanups != 0 || f.backend.deleted != 0 || f.labs.safety.hasPendingContainment() {
		t.Fatal("a contained cleanup reached the kernel, or was not finalized")
	}
}

func TestSnapshotRefusesPendingContainment(t *testing.T) {
	f := newTunnelFixture(t)
	f.labs.safety.beginOwnershipContainment()

	for _, onlySettled := range []bool{false, true} {
		if _, err := f.labs.snapshotWithSafety(onlySettled); !errors.Is(err, errLabBusy) {
			t.Fatalf("snapshot while a containment is pending: %v", err)
		}
	}
}

// A transition during an open window keeps its run from starting.
func TestSharedTrafficWindowInterrupted(t *testing.T) {
	for _, mode := range []string{"containment", "blocked", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			f, windows, _, lease := newTrafficWindowFixture(t)

			windows.inWindow = func() {
				switch mode {
				case "containment":
					f.labs.safety.beginOwnershipContainment()
				case "blocked":
					f.labs.safety.blockNewCreation()
				case "shutdown":
					f.labs.safety.beginShutdown()
				}
			}

			called := false

			err := f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001,
				func(context.Context) error {
					called = true
					return nil
				})

			if called || err == nil {
				t.Fatalf("the run started after the transition: %v", err)
			}

			switch mode {
			case "containment":
				if !errors.Is(err, errLabUncertain) || windows.cleanups != 0 {
					t.Fatalf("contained window: %v", err)
				}
			case "shutdown":
				if lab, _ := f.labs.labs.get(f.lab.ProfileID); !errors.Is(err, errLabUnavailable) || windows.cleanups != 0 ||
					lab.State != LabTunnelConfigured {
					t.Fatalf("a window ended by shutdown faulted or cleaned up: %v", err)
				}
			}
		})
	}
}
