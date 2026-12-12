//go:build linux

package transport

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

func TestManagedProcessLifecycle(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	p := testManaged(t, store, owner, childModeWait)
	if err := PrepareAndStart(ctx, p, owner); err != nil {
		t.Fatal(err)
	}
	c := liveChild(p)
	requireObserved(t, p, ResourcesPresent)
	if err := p.Health(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Retire(ctx, p, owner); err != nil {
		t.Fatal(err)
	}
	waitExited(t, c)
	requireObserved(t, p, ResourcesAbsent)
	if _, found, err := store.load(owner); found || err != nil {
		t.Fatalf("record left: %v %v", found, err)
	}
}

func TestManagedProcessAdoptedEscalates(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	first := testManaged(t, store, owner, childModeIgnoreTerm)
	if err := PrepareAndStart(ctx, first, owner); err != nil {
		t.Fatal(err)
	}
	c := liveChild(first)
	waitIgnoringTerm(t, c)
	if err := Retire(ctx, adopted(t, store, owner), owner); err != nil {
		t.Fatal(err)
	}
	waitExited(t, c)
}

// The production composition, root only: setpriv to the dedicated identity, the tag kept across it.
func TestManagedProcessDedicatedIdentity(t *testing.T) {
	requireRoot(t)
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	target, _ := rootTarget(t)
	p, err := newManagedProcess(Binding{owner: owner}, store, processSpec{
		launcher:    testLauncher(t),
		target:      target,
		credentials: childCredentials{uid: testDedicatedUID, gid: testDedicatedGID},
		launch:      Launch{Allowed: []string{childModeVariable}, Values: map[string]string{childModeVariable: childModeWait}},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.grace = testStopGrace
	t.Cleanup(func() { _ = Retire(ctx, p, owner) })
	if err := PrepareAndStart(ctx, p, owner); err != nil {
		t.Fatal(err)
	}
	found, err := p.scan.find(slotTag(owner))
	closeSlotProcesses(found)
	if err != nil || len(found) != 1 {
		t.Fatalf("tagged %d (%v)", len(found), err)
	}
	if err := Retire(ctx, p, owner); err != nil {
		t.Fatal(err)
	}
	requireObserved(t, p, ResourcesAbsent)
}

// A process of the account without a tag holds every slot: nothing reads Absent and nothing signals it.
func TestManagedProcessUntaggedAccountProcess(t *testing.T) {
	requireRoot(t)
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	target, _ := rootTarget(t)
	spec := processSpec{
		launcher:    testLauncher(t),
		target:      target,
		credentials: childCredentials{uid: testDedicatedUID, gid: testDedicatedGID},
		launch:      Launch{Allowed: []string{childModeVariable}, Values: map[string]string{childModeVariable: childModeWait}},
	}
	command, err := newChildCommand(spec.launcher, target, spec.credentials, spec.launch.Allowed, spec.launch.Values, nil)
	if err != nil {
		t.Fatal(err)
	}
	untagged := startTestChild(t, command)
	if err := awaitExecuted(t, untagged.record(owner, target)); err != nil {
		t.Fatal(err)
	}
	p, err := adoptManagedProcess(Binding{owner: owner}, store, spec)
	if err != nil {
		t.Fatal(err)
	}
	requireObserved(t, p, ResourcesUnknown)
	if err := Retire(ctx, p, owner); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("retire: %v", err)
	}
	relays := &RelayStore{store: store, scan: p.scan}
	if err := relays.RetireAll(ctx); !errors.Is(err, ErrProcessIdentity) {
		t.Fatalf("restart pass: %v", err)
	}
	if untagged.exited() {
		t.Fatal("an untagged process was signalled")
	}
}

func TestManagedProcessCannotStart(t *testing.T) {
	store, owner := testStore(t), uniqueOwner(t)
	p := testManaged(t, store, owner, childModeWait)
	p.command = func() (childCommand, error) { return testChildCommand("/nonexistent/transport", childModeWait), nil }
	err := PrepareAndStart(testContext(t), p, owner)
	if !errors.Is(err, ErrTransportStart) || errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("start: %v", err)
	}
	requireObserved(t, p, ResourcesAbsent)
}

// The store vanishing mid-start leaves the child stopped but nothing to prove it: retirement stays
// unconfirmed, so the reservation stays held.
func TestManagedProcessRollbackUnconfirmed(t *testing.T) {
	store, owner := testStore(t), uniqueOwner(t)
	p := testManaged(t, store, owner, childModeWait)
	p.check = func(context.Context, ProcessRecord) error {
		return errors.Join(os.RemoveAll(store.dir), ErrChildIdentity)
	}
	err := PrepareAndStart(testContext(t), p, owner)
	if !errors.Is(err, ErrTransportVerify) || !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("start: %v", err)
	}
	waitExited(t, liveChild(p))
	requireObserved(t, p, ResourcesUnknown)
}

func TestManagedProcessCleanupTimeout(t *testing.T) {
	for name, adopt := range map[string]bool{"own child": false, "adopted": true} {
		t.Run(name, func(t *testing.T) {
			ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
			first := testManaged(t, store, owner, childModeIgnoreTerm)
			first.grace = 300 * time.Millisecond
			if err := PrepareAndStart(ctx, first, owner); err != nil {
				t.Fatal(err)
			}
			waitIgnoringTerm(t, liveChild(first))
			p := first
			if adopt {
				p = adopted(t, store, owner)
				p.grace = first.grace
			}
			short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			if err := Retire(short, p, owner); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
				t.Fatalf("short retire: %v", err)
			}
			requireObserved(t, p, ResourcesPresent)
			if err := Retire(ctx, p, owner); err != nil {
				t.Fatalf("second retire: %v", err)
			}
			requireObserved(t, p, ResourcesAbsent)
		})
	}
}

func TestManagedProcessOtherGeneration(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	old := testManaged(t, store, owner, childModeWait)
	if err := PrepareAndStart(ctx, old, owner); err != nil {
		t.Fatal(err)
	}
	c := liveChild(old)
	newer := owner
	newer.Generation = otherGeneration()
	p := testManaged(t, store, newer, childModeWait)
	err := PrepareAndStart(ctx, p, newer)
	if !errors.Is(err, ErrTransportPrepare) || !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("newer start: %v", err)
	}
	if err := Retire(ctx, adopted(t, store, newer), newer); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("adopting newer retire: %v", err)
	}
	if c.exited() {
		t.Fatal("newer generation stopped the older child")
	}
	requireObserved(t, old, ResourcesPresent)
	if err := p.recoverSlot(ctx); err != nil {
		t.Fatal(err)
	}
	waitExited(t, c)
	if err := PrepareAndStart(ctx, p, newer); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
}

func TestManagedProcessUnreadableRecord(t *testing.T) {
	store, owner := testStore(t), uniqueOwner(t)
	if err := os.WriteFile(store.path(owner), []byte("{"), recordFileMode); err != nil {
		t.Fatal(err)
	}
	p := adopted(t, store, owner)
	requireObserved(t, p, ResourcesUnknown)
	err := PrepareAndStart(testContext(t), p, owner)
	if !errors.Is(err, ErrTransportPrepare) || !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("start: %v", err)
	}
}

// Two starts of one owner: one wins, the loser touches nothing, and one child at most is alive.
func TestManagedProcessConcurrentStarts(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	instances := []*managedProcess{testManaged(t, store, owner, childModeWait), testManaged(t, store, owner, childModeWait)}
	errs := make([]error, len(instances))
	var wg sync.WaitGroup
	for i, p := range instances {
		wg.Go(func() { errs[i] = PrepareAndStart(ctx, p, owner) })
	}
	wg.Wait()
	winner, loser := instances[0], instances[1]
	if errs[0] != nil {
		winner, loser = loser, winner
	}
	if (errs[0] == nil) == (errs[1] == nil) || liveChild(loser) != nil {
		t.Fatalf("results %v", errs)
	}
	stored, found, err := store.load(owner)
	if err != nil || !found || stored.record().Process != liveChild(winner).identity {
		t.Fatalf("record %v %v", found, err)
	}
	var ops sync.WaitGroup
	for range 4 {
		ops.Go(func() {
			_, _ = winner.Inspect(ctx)
			_ = winner.Health(ctx)
		})
	}
	if err := Retire(ctx, winner, owner); err != nil {
		t.Fatal(err)
	}
	ops.Wait()
	requireObserved(t, winner, ResourcesAbsent)
}

// A handle whose record now names another process, or none yet, stops nothing.
func TestManagedProcessStaleHandle(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	p := testManaged(t, store, owner, childModeWait)
	if err := PrepareAndStart(ctx, p, owner); err != nil {
		t.Fatal(err)
	}
	c := liveChild(p)
	err := errors.Join(store.remove(owner), store.reserve(owner, testStoreExecutable), store.commit(goneRecord(t, owner)))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(ctx); !errors.Is(err, ErrRecordLive) || c.exited() {
		t.Fatalf("stop: %v, child exited %v", err, c.exited())
	}
	if err := errors.Join(store.remove(owner), store.reserve(owner, testStoreExecutable)); err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(ctx); !errors.Is(err, ErrRecordLive) || c.exited() {
		t.Fatalf("stop over a pending record: %v, child exited %v", err, c.exited())
	}
}

// A zombie no one reaps still holds its PID: the stop stays unconfirmed until the reap.
func TestManagedProcessUnreapedZombie(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	p := adopted(t, store, owner)
	cmd := exec.Command(p.target.path)
	cmd.Env = []string{childModeVariable + "=" + childModeWait, childRaceExit}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	identity, err := captureProcess(cmd.Process.Pid)
	record := ProcessRecord{Owner: owner, Process: identity, Executable: p.target.identity}
	if err := errors.Join(err, store.reserve(owner, p.target.identity), store.commit(record)); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := Retire(short, p, owner); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("retire with a zombie: %v", err)
	}
	requireObserved(t, p, ResourcesPresent)
	reaped = true
	_ = cmd.Wait()
	if err := Retire(ctx, p, owner); err != nil {
		t.Fatal(err)
	}
}
