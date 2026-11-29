package control

import (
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

// Writers in parallel, each with its own handle as separate processes would have: none undoes another.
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

// A change that fails writes nothing; a lock held too long is reported, not waited for forever.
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

// One recovery owner per profile: a second is refused while the first lives, other profiles are not.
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
