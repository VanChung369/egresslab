package helperipc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

type coordinationVerifyBackend struct {
	LabBackend

	run func(context.Context, string) error
}

func (b *coordinationVerifyBackend) Verify(ctx context.Context, namespace string) error {
	return b.run(ctx, namespace)
}

func TestProfileCoordinationTwoSealedVerifications(t *testing.T) {
	f := newTunnelFixture(t)
	other := f.createLab(t, tunnelTestProfile)
	third := f.createLab(t, "profile_00000000000000cc")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

	var wg sync.WaitGroup

	defer func() {
		cancel()
		wg.Wait()
	}()

	entered := make(chan string, 2)
	finish := make(chan struct{})
	results := make(chan error, 2)

	f.labs.backend = &coordinationVerifyBackend{
		LabBackend: f.labs.backend,
		run: func(ctx context.Context, namespace string) error {
			entered <- namespace

			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}

	for _, lab := range []LabInfo{f.lab, other} {
		wg.Add(1)

		go func(lab LabInfo) {
			defer wg.Done()

			_, err := f.labs.execute(ctx, existingLabRequest(OpVerifyLab, lab), f.verifier)
			results <- err
		}(lab)
	}

	seen := make(map[string]bool)

	for range 2 {
		select {
		case namespace := <-entered:
			seen[namespace] = true
		case err := <-results:
			t.Fatalf("a verification ended before the overlap: %v", err)
		case <-ctx.Done():
			t.Fatal("the verifications did not overlap")
		}
	}

	if !seen[f.lab.Namespace] || !seen[other.Namespace] {
		t.Fatal("a verification is missing")
	}

	if _, err := f.labs.execute(ctx, existingLabRequest(OpVerifyLab, f.lab), f.verifier); !errors.Is(err, errLabBusy) {
		t.Fatalf("same-profile operation: %v", err)
	}

	unknown := LabInfo{ProfileID: "profile_00000000000000aa", Namespace: other.Namespace}
	if _, err := f.labs.execute(ctx, existingLabRequest(OpVerifyLab, unknown), f.verifier); !errors.Is(err, errLabNotFound) {
		t.Fatalf("verification of an unknown profile beside the readers: %v", err)
	}

	if f.labs.mu.TryLock() {
		f.labs.mu.Unlock()
		t.Fatal("an exclusive operation bypassed the readers")
	}

	for _, req := range []Request{
		existingLabRequest(OpDeleteLab, third),
		existingLabRequest(OpDisconnect, third),
		f.connectRequestFor(third),
		f.mint(helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: "profile_00000000000000dd"}),
	} {
		if _, err := f.labs.execute(ctx, req, f.verifier); !errors.Is(err, errLabBusy) {
			t.Fatalf("%s beside the readers: %v", req.Operation, err)
		}
	}

	if labs, err := f.labs.snapshot(); err != nil || len(labs) != 3 {
		t.Fatalf("settled snapshot unavailable: %v", err)
	}

	close(finish)

	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("a verification did not finish")
		}
	}

	wg.Wait()

	if len(f.labs.profileOps.held) != 0 {
		t.Fatal("profile guards leaked")
	}

	if !f.labs.mu.TryLock() {
		t.Fatal("the coordination lock leaked")
	}

	f.labs.mu.Unlock()
}

func TestProfileCoordinationMetadataBesideVerify(t *testing.T) {
	f, backend, other := newProfileIsolationFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	entered := make(chan struct{})
	finish := make(chan struct{})
	done := make(chan error, 1)

	f.labs.backend = &coordinationVerifyBackend{
		LabBackend: f.labs.backend,
		run: func(ctx context.Context, namespace string) error {
			if namespace != other.Namespace {
				return errors.New("unexpected namespace")
			}

			close(entered)

			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}

	go func() {
		_, err := f.labs.execute(ctx, existingLabRequest(OpVerifyLab, other), f.verifier)
		done <- err
	}()

	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("verification refused: %v", err)
	case <-ctx.Done():
		t.Fatal("verification never started")
	}

	defer func() {
		cancel()
		<-done
	}()

	intent := generationTargetIntent(f.lab)

	target, err := f.labs.readMultiProbeTarget(ctx, &intent, f.verifier, multiProbeTestRuntimeID)
	if err != nil || target.TunnelGeneration != backend.generation {
		t.Fatalf("target blocked or incorrect: %v", err)
	}

	if _, err := f.labs.readMultiProbePolicy(ctx, f.verifier, multiProbeTestRuntimeID); err != nil {
		t.Fatalf("policy blocked by a verification: %v", err)
	}

	// A configured tunnel's verification may contain, so it stays exclusive.
	if _, err := f.labs.execute(ctx, existingLabRequest(OpVerifyLab, f.lab), f.verifier); !errors.Is(err, errLabBusy) {
		t.Fatalf("a configured verification bypassed the coordinator: %v", err)
	}

	close(finish)
}

func TestProfileCoordinationShutdownDrainsReaders(t *testing.T) {
	f := newTunnelFixture(t)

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

	done := make(chan error, 1)

	go func() { done <- f.labs.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()

	for !f.labs.safety.isClosed() {
		select {
		case <-ctx.Done():
			t.Fatal("shutdown was not published")
		case <-tick.C:
		}
	}

	if _, err := f.labs.snapshot(); !errors.Is(err, errLabUnavailable) {
		t.Fatalf("snapshot during shutdown: %v", err)
	}

	releaseA()

	select {
	case err := <-done:
		t.Fatalf("shutdown bypassed the second reader: %v", err)
	default:
	}

	releaseB()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("shutdown did not drain the readers")
	}

	if f.labs.labs.count() != 0 || f.backend.deleted != 1 {
		t.Fatal("shutdown cleanup incomplete")
	}
}

func TestProfileOperationModeRefusesUnknown(t *testing.T) {
	f := newTunnelFixture(t)

	if release, ok := f.labs.tryLockProfileOperationMode(f.lab.ProfileID, profileOperationMode(99)); ok {
		release()
		t.Fatal("an unknown mode was granted")
	}

	release, ok := f.labs.tryLockProfileOperationMode(f.lab.ProfileID, profileOperationExclusive)
	if !ok {
		t.Fatal("an unknown mode leaked its guard or lock")
	}

	release()
}
