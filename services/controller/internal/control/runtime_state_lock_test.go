package control

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

const lockTestRuntime = "runtime_000000000000000000000000000000aa"

func trustLockTestRuntime(t *testing.T, dir string) {
	t.Helper()

	_, err := UpdateRuntimeState(dir, func(s *RuntimeState) error {
		return s.Trust(TrustedRuntime{ID: lockTestRuntime, Provider: "wsl", Target: "Ubuntu-A",
			PublicKeySHA256: strings.Repeat("ab", 32), TrustedAt: time.Unix(1795500000, 0).UTC()})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Each writer has its own handle, as separate processes would.
func TestUpdateRuntimeStateSerializesWriters(t *testing.T) {
	dir := t.TempDir()
	trustLockTestRuntime(t, dir)

	const writers = 16

	var wg sync.WaitGroup
	errs := make(chan error, writers)

	for i := range writers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			_, err := UpdateRuntimeState(dir, func(s *RuntimeState) error {
				// Widens the window a lost update would need.
				time.Sleep(2 * time.Millisecond)

				return s.SetBinding(RuntimeBinding{ProfileID: fmt.Sprintf("profile_%016x", i), RuntimeID: lockTestRuntime,
					UpdatedAt: time.Unix(1795500000, 0).UTC()})
			})
			errs <- err
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	state, err := LoadRuntimeState(dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(state.Bindings) != writers || len(state.Runtimes) != 1 {
		t.Fatalf("bindings %d of %d, runtimes %d", len(state.Bindings), writers, len(state.Runtimes))
	}
}

func TestUpdateRuntimeStateRefusals(t *testing.T) {
	dir := t.TempDir()
	trustLockTestRuntime(t, dir)

	refused := errors.New("refused")

	if _, err := UpdateRuntimeState(dir, func(s *RuntimeState) error {
		s.Runtimes = nil
		return refused
	}); !errors.Is(err, refused) {
		t.Fatalf("failing change: %v", err)
	}

	if state, err := LoadRuntimeState(dir); err != nil || len(state.Runtimes) != 1 {
		t.Fatalf("a failing change was written: %v", err)
	}

	saved := runtimeStateLockWait
	runtimeStateLockWait = 100 * time.Millisecond
	t.Cleanup(func() { runtimeStateLockWait = saved })

	held, err := lockRuntimeState(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	if _, err := UpdateRuntimeState(dir, func(*RuntimeState) error { return nil }); !errors.Is(err, ErrRuntimeStateBusy) {
		t.Fatalf("held lock: %v", err)
	}
}

func TestLockProfileRecovery(t *testing.T) {
	dir := t.TempDir()
	profile, other := "profile_00000000000000aa", "profile_00000000000000bb"

	first, err := LockProfileRecovery(dir, profile)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := LockProfileRecovery(dir, profile); !errors.Is(err, ErrProfileSupervised) {
		t.Fatalf("second owner: %v", err)
	}

	otherOwner, err := LockProfileRecovery(dir, other)
	if err != nil {
		t.Fatalf("another profile: %v", err)
	}
	defer otherOwner.Close()

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	again, err := LockProfileRecovery(dir, profile)
	if err != nil {
		t.Fatalf("after the first owner ended: %v", err)
	}
	defer again.Close()

	if _, err := LockProfileRecovery(dir, "../profile"); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid profile: %v", err)
	}
}

// The profile's recovery owner runs create-lab itself, so the recovery lock does not block this one.
func TestLockProfileBindingWaitEndsWithItsContext(t *testing.T) {
	saved := profileLockPoll
	profileLockPoll = time.Minute
	t.Cleanup(func() { profileLockPoll = saved })

	dir := t.TempDir()
	profile := "profile_00000000000000aa"
	held, err := LockProfileBinding(t.Context(), dir, profile, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	done := make(chan error, 1)
	go func() {
		file, err := LockProfileBinding(ctx, dir, profile, time.Minute)
		if file != nil {
			_ = file.Close()
		}
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, ErrProfileBindingBusy) || !errors.Is(err, context.Canceled) {
			t.Fatalf("a canceled waiter: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a canceled waiter slept through its cancel")
	}
}

func TestLockProfileBinding(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	profile, other := "profile_00000000000000aa", "profile_00000000000000bb"

	supervisor, err := LockProfileRecovery(dir, profile)
	if err != nil {
		t.Fatal(err)
	}
	defer supervisor.Close()

	first, err := LockProfileBinding(ctx, dir, profile, 0)
	if err != nil {
		t.Fatalf("beside the recovery owner: %v", err)
	}

	if _, err := LockProfileBinding(ctx, dir, profile, 100*time.Millisecond); !errors.Is(err, ErrProfileBindingBusy) {
		t.Fatalf("second holder: %v", err)
	}

	canceled, cancel := context.WithCancel(ctx)
	time.AfterFunc(100*time.Millisecond, cancel)

	started := time.Now()
	if _, err := LockProfileBinding(canceled, dir, profile, time.Minute); !errors.Is(err, ErrProfileBindingBusy) ||
		!errors.Is(err, context.Canceled) || time.Since(started) > 10*time.Second {
		t.Fatalf("a canceled waiter: %v after %s", err, time.Since(started))
	}

	otherHolder, err := LockProfileBinding(ctx, dir, other, 0)
	if err != nil {
		t.Fatalf("another profile: %v", err)
	}
	defer otherHolder.Close()

	// Released while a waiter still waits.
	time.AfterFunc(200*time.Millisecond, func() { _ = first.Close() })

	again, err := LockProfileBinding(ctx, dir, profile, 10*time.Second)
	if err != nil {
		t.Fatalf("after the first holder ended: %v", err)
	}
	defer again.Close()

	// An ended context gets nothing, not even a free lock.
	ended, end := context.WithCancel(ctx)
	end()

	if file, err := LockProfileBinding(ended, dir, "profile_00000000000000cc", time.Second); !errors.Is(err, context.Canceled) {
		if file != nil {
			_ = file.Close()
		}

		t.Fatalf("an ended context: %v", err)
	}

	if _, err := LockProfileBinding(ctx, dir, "../profile", 0); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid profile: %v", err)
	}
}
