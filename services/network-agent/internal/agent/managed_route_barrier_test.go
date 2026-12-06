package agent

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const awaitLimit = 5 * time.Second

// pauseAt holds the first ip command containing match, outside the fake's mutex, until resume; reached
// closes when it is held. Other commands go on, and the test's end resumes it.
func (k *routeKernel) pauseAt(match string) (reached <-chan struct{}, resume func()) {
	held, release := make(chan struct{}), make(chan struct{})

	var paused atomic.Bool
	var once sync.Once

	resume = func() { once.Do(func() { close(release) }) }
	k.t.Cleanup(resume)

	k.gate = func(args []string) {
		if strings.Contains(strings.Join(args, " "), match) && paused.CompareAndSwap(false, true) {
			close(held)
			<-release
		}
	}

	return held, resume
}

// holdAt blocks the first wait until release; entered closes when it blocks. The test's end releases it.
func holdAt(t *testing.T) (entered <-chan struct{}, wait, release func()) {
	in, out := make(chan struct{}), make(chan struct{})

	var held, freed sync.Once

	release = func() { freed.Do(func() { close(out) }) }
	t.Cleanup(release)

	wait = func() {
		held.Do(func() {
			close(in)
			<-out
		})
	}

	return in, wait, release
}

// guardTakenAt closes its channel the first time a guard wait finds namespace's guard taken.
func guardTakenAt(m *NetNSLabManager, namespace string) <-chan struct{} {
	taken := make(chan struct{})

	var once sync.Once

	m.guardTaken = func(ns string) {
		if ns == namespace {
			once.Do(func() { close(taken) })
		}
	}

	return taken
}

// goErr runs call on a worker that has started when goErr returns; the test's end waits for it.
func (k *routeKernel) goErr(call func() error) <-chan error {
	done, started := make(chan error, 1), make(chan struct{})

	k.workers.Add(1)

	go func() {
		defer k.workers.Done()

		close(started)
		done <- call()
	}()

	<-started

	return done
}

// joinWorkers cancels the workers' context, after every pause was resumed, and waits for them.
func (k *routeKernel) joinWorkers() {
	k.stop()

	joined := make(chan struct{})

	go func() {
		k.workers.Wait()
		close(joined)
	}()

	select {
	case <-joined:
	case <-time.After(awaitLimit):
		k.t.Error("a worker outlived the test")
	}
}

func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(awaitLimit):
		t.Fatalf("%s never came", what)
		panic("unreachable")
	}
}

func requireDone(t *testing.T, calls map[string]<-chan error) {
	t.Helper()

	for name, done := range calls {
		if err := await(t, done, name); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// requireStillWaiting: the call has not returned after several of the 20 ms polling ticks.
func requireStillWaiting(t *testing.T, done <-chan error, what string) {
	t.Helper()

	select {
	case err := <-done:
		t.Fatalf("%s did not wait: %v", what, err)
	case <-time.After(100 * time.Millisecond):
	}
}

// waitFor polls ready until it holds, failing the test after awaitLimit.
func waitFor(t *testing.T, ready func() bool, what string) {
	t.Helper()

	for deadline := time.Now().Add(awaitLimit); !ready(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
	}
}

// waitForQueuedWriter returns once a writer is blocked in manager.mu.Lock: only then is a new read lock
// refused while readers hold it. lockTopology only tries, so it never counts.
func waitForQueuedWriter(t *testing.T, m *NetNSLabManager) {
	t.Helper()

	waitFor(t, func() bool {
		if m.mu.TryRLock() {
			m.mu.RUnlock()
			return false
		}

		return true
	}, "a queued writer")
}
