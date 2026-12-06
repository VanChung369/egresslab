package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

type lockResult struct {
	unlock func()
	err    error
}

func waitingCleanups(m *NetNSLabManager) int {
	m.windowMu.Lock()
	defer m.windowMu.Unlock()

	return m.cleanups
}

func goLockTopology(k *routeKernel, b *ManagedTunnelBackend) <-chan lockResult {
	done := make(chan lockResult, 1)

	k.goErr(func() error {
		unlock, err := b.lockTopology(k.ctx)
		done <- lockResult{unlock, err}

		return err
	})

	return done
}

// The two labs' guards, passed on in turns with each taken before the last is released, never leave the
// read lock free. A cleanup waiting for the write lock refuses the next one, so it gets the lock, and
// guards are given again after it.
func TestWaitingCleanupBarsNewGuards(t *testing.T) {
	b, k := newRouteFixture(t)
	m := b.sealed.manager

	held, ok := m.tryLockTrafficNamespace(routeLab)
	if !ok {
		t.Fatal("guard")
	}

	locked := goLockTopology(k, b)
	refused := false

	for i, deadline := 1, time.Now().Add(awaitLimit); !refused && time.Now().Before(deadline); i++ {
		next, ok := m.tryLockTrafficNamespace([]string{routeLab, routeOther}[i%2])
		held()
		held, refused = next, !ok
	}

	if !refused {
		held()
		t.Fatal("the guards kept the cleanup out")
	}

	r := await(t, locked, "the write lock")
	if r.err != nil {
		t.Fatal(r.err)
	}

	r.unlock()

	release, ok := m.tryLockTrafficNamespace(routeLab)
	if !ok || waitingCleanups(m) != 0 {
		t.Fatal("guards not given again after the cleanup")
	}

	release()
}

// A cleanup that gives up reopens the guards at once, while the guard it waited on is still held.
func TestCancelledCleanupReopensGuards(t *testing.T) {
	b, _ := newRouteFixture(t)
	m := b.sealed.manager

	held, ok := m.tryLockTrafficNamespace(routeOther)
	if !ok {
		t.Fatal("guard")
	}
	defer held()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, err := b.lockTopology(ctx); !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("lock: %v", err)
	}

	release, ok := m.tryLockTrafficNamespace(routeLab)
	if !ok {
		t.Fatal("guards stayed closed after the cleanup gave up")
	}

	release()
}
