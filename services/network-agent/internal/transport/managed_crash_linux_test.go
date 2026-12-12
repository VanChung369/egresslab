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
// its slot is signalled, not even a child it already started.
func TestManagedProcessPendingRecordOfALiveWriter(t *testing.T) {
	ctx, store, owner := testContext(t), testStore(t), uniqueOwner(t)
	if err := store.reserve(owner, testStoreExecutable); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(-1, 0, 0)
	if err := os.Chtimes(store.path(owner), old, old); err != nil {
		t.Fatal(err)
	}
	p := adopted(t, store, owner)
	command := testChildCommand(p.target.path, childModeWait)
	if err := tagCommand(command, owner); err != nil {
		t.Fatal(err)
	}
	starting := startTestChild(t, command)
	if err := Retire(ctx, p, owner); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("retired a live writer's pending record: %v", err)
	}
	if err := p.recoverSlot(ctx); !errors.Is(err, ErrRecordLive) {
		t.Fatalf("recovered over a live writer: %v", err)
	}
	if err := processPresent(starting.identity); err != nil {
		t.Fatalf("the live writer's child was stopped: %v", err)
	}
	requireObserved(t, p, ResourcesUnknown)
	if stored, found, err := store.load(owner); !found || err != nil || !stored.pending() {
		t.Fatalf("pending record: %v %v", found, err)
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
