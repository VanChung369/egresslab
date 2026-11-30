package helperipc

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestProfileOperationLocksIndependent(t *testing.T) {
	var r profileOperationLocks

	a, ok := r.tryAcquire(lifecycleProfile)
	if !ok {
		t.Fatal("A refused")
	}

	if _, ok := r.tryAcquire(lifecycleProfile); ok {
		t.Fatal("A acquired twice")
	}

	b, ok := r.tryAcquire(tunnelTestProfile)
	if !ok {
		t.Fatal("B blocked by A")
	}

	if !a.release() || !b.release() {
		t.Fatal("release failed")
	}

	if len(r.held) != 0 {
		t.Fatal("guard leak")
	}

	if _, ok := r.tryAcquire(""); ok || len(r.held) != 0 {
		t.Fatal("an empty profile acquired")
	}
}

func TestProfileOperationLocksStaleRelease(t *testing.T) {
	var r profileOperationLocks

	old, ok := r.tryAcquire(lifecycleProfile)
	if !ok || !old.release() {
		t.Fatal("old guard failed")
	}

	next, ok := r.tryAcquire(lifecycleProfile)
	if !ok {
		t.Fatal("replacement refused")
	}

	if old.release() {
		t.Fatal("a stale guard released its replacement")
	}

	if _, ok := r.tryAcquire(lifecycleProfile); ok {
		t.Fatal("replacement not protected")
	}

	if !next.release() {
		t.Fatal("replacement release failed")
	}
}

func TestProfileOperationLocksConcurrent(t *testing.T) {
	var r profileOperationLocks
	var inside, acquired atomic.Int32
	var wg sync.WaitGroup

	for range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for range 1000 {
				guard, ok := r.tryAcquire(lifecycleProfile)
				if !ok {
					continue
				}

				if inside.Add(1) != 1 {
					t.Error("overlapping profile operations")
				}

				acquired.Add(1)
				inside.Add(-1)

				if !guard.release() {
					t.Error("release failed")
				}
			}
		}()
	}

	wg.Wait()

	if acquired.Load() == 0 || inside.Load() != 0 || len(r.held) != 0 {
		t.Fatal("missing acquisition or leaked guard")
	}
}

func TestProfileOperationLegacyLockFailureDoesNotLeak(t *testing.T) {
	var l LabLifecycle

	l.mu.Lock()
	release, ok := l.tryLockProfileOperation(lifecycleProfile)
	l.mu.Unlock()

	if ok || release != nil {
		t.Fatal("global lock bypassed")
	}

	release, ok = l.tryLockProfileOperation(lifecycleProfile)
	if !ok {
		t.Fatal("profile guard leaked")
	}

	release()

	if len(l.profileOps.held) != 0 || !l.mu.TryLock() {
		t.Fatal("guard or lifecycle lock leaked")
	}

	l.mu.Unlock()
}

func TestProfileOperationConnectPreservesCapability(t *testing.T) {
	f := newTunnelFixture(t)
	req := f.connectRequest()

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("guard refused")
	}

	_, err := f.execute(req)
	guard.release()

	if !errors.Is(err, errLabBusy) || f.tunnels.connects != 0 {
		t.Fatalf("a busy profile reached the backend: %v", err)
	}

	if _, err := f.execute(req); err != nil {
		t.Fatalf("the capability was consumed: %v", err)
	}

	if f.tunnels.connects != 1 || len(f.labs.profileOps.held) != 0 {
		t.Fatal("invalid connect or leaked guard")
	}
}

func TestProfileOperationCandidatePreservesEvidence(t *testing.T) {
	f, backend, req := newVerifiedCandidateFixture(t)

	state := f.labs.tunnelStates.lookupPublished(f.lab.ProfileID)
	if state == nil {
		t.Fatal("missing tunnel state")
	}

	evidence := state.verifiedEvidence
	verifies := backend.verifies

	guard, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
	if !ok {
		t.Fatal("guard refused")
	}

	_, err := runCandidateRequest(f, req)
	guard.release()

	if !errors.Is(err, errLabBusy) {
		t.Fatalf("busy candidate operation: %v", err)
	}

	if state.verifiedEvidence != evidence || backend.verifies != verifies {
		t.Fatal("the refusal changed the evidence or reached the backend")
	}

	if _, err := runCandidateRequest(f, req); err != nil {
		t.Fatalf("candidate refused after release: %v", err)
	}

	if len(f.labs.profileOps.held) != 0 {
		t.Fatal("guard leak")
	}
}

// Every converted entry point answers LAB_BUSY while its own profile's guard is held, reaches no
// backend and keeps its capability; another profile's guard does not hold it back.
func TestProfileOperationGuardsEveryEntryPoint(t *testing.T) {
	ctx := context.Background()

	type entry func(*testing.T) (f *tunnelFixture, run func() error, work func() int)

	for name, setup := range map[string]entry{
		"prepare lease": func(t *testing.T) (*tunnelFixture, func() error, func() int) {
			f, backend, req := newPreparedLeaseFixture(t)
			run := func() error { _, err := runPrepareLease(f, req); return err }

			return f, run, func() int { return backend.calls + backend.verifies }
		},
		"multi-source probe": func(t *testing.T) (*tunnelFixture, func() error, func() int) {
			f, backend := newGenerationProbeFixture(t)
			req := f.mint(generationProbeIntent(t, f.lab, backend.pin.String(), backend.generation))
			run := func() error { _, err := f.labs.executeMultiProbe(ctx, req, f.verifier); return err }

			return f, run, func() int { return backend.calls + backend.verifies }
		},
		"probe target": func(t *testing.T) (*tunnelFixture, func() error, func() int) {
			f, backend := newGenerationProbeFixture(t)
			intent := generationTargetIntent(f.lab)
			run := func() error {
				_, err := f.labs.readMultiProbeTarget(ctx, &intent, f.verifier, multiProbeTestRuntimeID)
				return err
			}

			return f, run, func() int { return backend.calls + backend.verifies }
		},
		"single-source probe": func(t *testing.T) (*tunnelFixture, func() error, func() int) {
			f, backend := newProbeFixture(t)
			req := f.mint(probeIntent(f.lab))
			run := func() error { _, err := f.labs.executeProbe(ctx, req, f.verifier); return err }

			return f, run, func() int { return backend.probeCalls + backend.verifies }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, run, work := setup(t)

			other, ok := f.labs.profileOps.tryAcquire(tunnelTestProfile)
			if !ok {
				t.Fatal("other guard refused")
			}

			own, ok := f.labs.profileOps.tryAcquire(f.lab.ProfileID)
			if !ok {
				t.Fatal("own guard refused")
			}

			before := work()

			if err := run(); !errors.Is(err, errLabBusy) || work() != before {
				t.Fatalf("a busy profile went ahead: %v", err)
			}

			own.release()

			if err := run(); err != nil {
				t.Fatalf("refused beside another profile's operation, or its capability was consumed: %v", err)
			}

			if !other.release() || len(f.labs.profileOps.held) != 0 {
				t.Fatal("guard leak")
			}
		})
	}
}
