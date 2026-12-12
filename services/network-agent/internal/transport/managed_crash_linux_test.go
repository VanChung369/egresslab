//go:build linux

package transport

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestManagedProcessAfterHelperCrash(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	identity := crashHelper(t, store, owner, helperStart)
	p := adopted(t, store, owner)
	requireObserved(t, p, ResourcesPresent)
	if err := p.Health(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testManaged(t, store, owner, childModeWait).Stop(ctx); !errors.Is(err, ErrRecordLive) {
		t.Fatalf("instance that did not adopt stopped it: %v", err)
	}
	err := PrepareAndStart(ctx, p, owner)
	if !errors.Is(err, ErrTransportRetirementUnconfirmed) || processPresent(identity) != nil {
		t.Fatalf("start over the adopted relay: %v", err)
	}
	if err := Retire(ctx, p, owner); err != nil {
		t.Fatal(err)
	}
	requireObserved(t, p, ResourcesAbsent)
	requireGone(t, identity)
}

// A pending record names no PID, only its writer: the slot reads Unknown until an adopting stop, once the
// writer is gone, has ended every tagged process.
func TestManagedProcessCrashBeforeCommit(t *testing.T) {
	for _, mode := range []string{helperReserve, helperUncommitted} {
		t.Run(mode, func(t *testing.T) {
			ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
			identity := crashHelper(t, store, owner, mode)
			p := adopted(t, store, owner)
			requireObserved(t, p, ResourcesUnknown)
			if err := Retire(ctx, testManaged(t, store, owner, childModeWait), owner); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
				t.Fatalf("retire without adopting: %v", err)
			}
			if err := Retire(ctx, p, owner); err != nil {
				t.Fatal(err)
			}
			if _, found, err := store.load(owner); found || err != nil {
				t.Fatalf("pending record left: %v %v", found, err)
			}
			if identity.PID > 0 {
				requireGone(t, identity)
			}
		})
	}
}

// A writer that still runs may yet start the record's child unseen, however old the record: nothing in
// its slot is signalled, neither a child it already started nor one of another generation.
func TestManagedProcessPendingRecordOfALiveWriter(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	p, children := liveWriterSlot(t, store, owner)
	if err := Retire(ctx, p, owner); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("retired a live writer's pending record: %v", err)
	}
	if err := p.recoverSlot(ctx); !errors.Is(err, ErrRecordLive) {
		t.Fatalf("recovered over a live writer: %v", err)
	}
	requireRunning(t, children)
	requireObserved(t, p, ResourcesUnknown)
	if stored, found, err := store.load(owner); !found || err != nil || !stored.pending() {
		t.Fatalf("pending record: %v %v", found, err)
	}
}

func TestRelayStoreSparesALiveWriter(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	relays := testRelays(t, store)
	_, children := liveWriterSlot(t, store, owner)
	if err := relays.RetireAll(ctx); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("restart pass over a live writer: %v", err)
	}
	requireRunning(t, children)
}

// liveWriterSlot leaves owner's record pending for a year under this test's process as its writer, with
// a tagged child in its slot and one of an older generation.
func liveWriterSlot(t *testing.T, store processStore, owner Owner) (*managedProcess, []*child) {
	t.Helper()
	if err := store.reserve(owner, testStoreExecutable); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(-1, 0, 0)
	if err := os.Chtimes(store.path(owner), old, old); err != nil {
		t.Fatal(err)
	}
	p := adopted(t, store, owner)
	older := owner
	older.Generation = otherGeneration()
	var children []*child
	for _, tag := range []Owner{owner, older} {
		command := testChildCommand(p.target.path, childModeWait)
		if err := tagCommand(command, tag); err != nil {
			t.Fatal(err)
		}
		children = append(children, startTestChild(t, command))
	}
	return p, children
}

// requireRunning fails if a child exited or was signalled; a zombie still reads as present, so its exit
// gets a moment to be seen.
func requireRunning(t *testing.T, children []*child) {
	t.Helper()
	for _, c := range children {
		select {
		case <-c.done:
			t.Fatal("a process in the live writer's slot was stopped")
		case <-time.After(100 * time.Millisecond):
		}
		if err := processPresent(c.identity); err != nil {
			t.Fatalf("a process in the live writer's slot is gone: %v", err)
		}
	}
}

func TestManagedProcessLostRecord(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	identity := crashHelper(t, store, owner, helperStart)
	if err := os.Remove(store.path(owner)); err != nil {
		t.Fatal(err)
	}
	fresh := testManaged(t, store, owner, childModeWait)
	requireObserved(t, fresh, ResourcesPresent)
	err := PrepareAndStart(ctx, fresh, owner)
	if !errors.Is(err, ErrTransportPrepare) || !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("start over an orphan: %v", err)
	}
	if processPresent(identity) != nil {
		t.Fatal("an instance that did not adopt stopped the orphan")
	}
	if err := Retire(ctx, adopted(t, store, owner), owner); err != nil {
		t.Fatal(err)
	}
	requireGone(t, identity)
}

func TestManagedProcessGrandchildKeepsSlot(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	p := testManaged(t, store, owner, childModeLeak)
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitExited(t, liveChild(p))
	deadline := time.Now().Add(testWaitLimit)
	for found := 0; found == 0; time.Sleep(testPollInterval) {
		tagged, _ := p.scan.find(slotTag(owner))
		closeSlotProcesses(tagged)
		if found = len(tagged); time.Now().After(deadline) {
			t.Fatal("grandchild never seen")
		}
	}
	requireObserved(t, p, ResourcesPresent)
	if err := Retire(ctx, p, owner); err != nil {
		t.Fatal(err)
	}
	requireObserved(t, p, ResourcesAbsent)
}

func TestManagedProcessOtherGenerationLostRecord(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	identity := crashHelper(t, store, owner, helperStart)
	if err := os.Remove(store.path(owner)); err != nil {
		t.Fatal(err)
	}
	newer := owner
	newer.Generation = otherGeneration()
	p := testManaged(t, store, newer, childModeWait)
	requireObserved(t, p, ResourcesUnknown)
	if err := PrepareAndStart(ctx, p, newer); !errors.Is(err, ErrTransportPrepare) {
		t.Fatalf("newer start: %v", err)
	}
	if err := p.recoverSlot(ctx); err != nil {
		t.Fatal(err)
	}
	requireGone(t, identity)
	if err := PrepareAndStart(ctx, p, newer); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
}
