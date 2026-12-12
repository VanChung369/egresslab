//go:build linux

package transport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testRelays scans the test's own uid, as managedFor does.
func testRelays(t *testing.T, store processStore) *RelayStore {
	t.Helper()
	relays, err := OpenRelayStore(store.dir, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	found, err := relays.scan.find("")
	closeSlotProcesses(found)
	if err != nil {
		t.Skip("a process of this uid cannot be read: the tag scan needs a uid only relays use")
	}
	if len(found) > 0 {
		t.Skip("tagged processes of this uid already run: RetireAll would end another run's children")
	}
	return relays
}

func writeStoreFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), recordFileMode); err != nil {
		t.Fatal(err)
	}
}

func TestRecordSlot(t *testing.T) {
	owner := testOwner()
	name := filepath.Base(processStore{}.path(owner))
	if slot, ok := recordSlot(name); !ok || slot != (Owner{LabNamespace: owner.LabNamespace, Role: owner.Role}) {
		t.Fatalf("%s: %v %v", name, slot, ok)
	}
	for _, bad := range []string{
		strings.TrimSuffix(name, recordSuffix), name + ".old", "egresslab-lab-0.entry.json",
		owner.LabNamespace + ".relay.json", owner.LabNamespace + ".entry.x.json", recordSuffix,
	} {
		if _, ok := recordSlot(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestOpenRelayStore(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "transport")
	if _, err := OpenRelayStore(missing, uint32(os.Getuid())); !errors.Is(err, ErrStoreNotInitialized) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("open created the folder")
	}
	store := testStore(t)
	temporary := filepath.Join(store.dir, ".egresslab-record-1.tmp")
	writeStoreFile(t, temporary, "{")
	if err := testRelays(t, store).RetireAll(testContext(t)); err != nil {
		t.Fatalf("store with only a temporary file: %v", err)
	}
	if _, err := os.Lstat(temporary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary file kept: %v", err)
	}
}

func TestRelayStoreReportsWhatItCannotRead(t *testing.T) {
	store := testStore(t)
	relays := testRelays(t, store)
	saved := procRoot
	t.Cleanup(func() { procRoot = saved })
	procRoot = filepath.Join(t.TempDir(), "missing")
	err := relays.RetireAll(testContext(t))
	procRoot = saved
	if !errors.Is(err, ErrTransportRetirementUnconfirmed) || !errors.Is(err, ErrProcessIdentity) {
		t.Fatalf("failed scan: %v", err)
	}
	temporary := filepath.Join(store.dir, ".egresslab-record-1.tmp")
	writeStoreFile(t, temporary, "{")
	if err := os.Chmod(store.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := relays.RetireAll(testContext(t)); !errors.Is(err, ErrRecordInvalid) {
		t.Fatalf("store opened to others: %v", err)
	}
	if _, err := os.Lstat(temporary); err != nil {
		t.Fatalf("temporary file removed from an unsafe store: %v", err)
	}
	if err := os.RemoveAll(store.dir); err != nil {
		t.Fatal(err)
	}
	if err := relays.RetireAll(testContext(t)); !errors.Is(err, ErrRecordInvalid) {
		t.Fatalf("removed store: %v", err)
	}
}

// A stop during the wait ends the pass at once; the young record stays and is reported.
func TestRelayStoreWaitEndsWithItsContext(t *testing.T) {
	store := testStore(t)
	relays := testRelays(t, store)
	owner := uniqueOwner(t)
	crashHelper(t, store, owner, helperReserve)
	relays.settle = time.Minute
	ctx, cancel := context.WithTimeout(testContext(t), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := relays.RetireAll(ctx)
	if !errors.Is(err, ErrTransportRetirementUnconfirmed) || !strings.Contains(err.Error(), owner.LabNamespace) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > testWaitLimit {
		t.Fatal("the wait outlived its context")
	}
	if _, found, err := store.load(owner); !found || err != nil {
		t.Fatalf("young record removed: %v %v", found, err)
	}
}

// A helper restarted right after a reserve waits out the record's settle once, then removes it.
func TestRelayStoreWaitsOutAYoungRecord(t *testing.T) {
	store := testStore(t)
	relays := testRelays(t, store)
	owner := uniqueOwner(t)
	crashHelper(t, store, owner, helperReserve)
	relays.settle = time.Second
	now := time.Now()
	if err := os.Chtimes(store.path(owner), now, now); err != nil {
		t.Fatal(err)
	}
	if err := relays.RetireAll(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if time.Since(now) < relays.settle {
		t.Fatal("record removed before it settled")
	}
	if _, found, err := store.load(owner); found || err != nil {
		t.Fatalf("record left: %v %v", found, err)
	}
}

// One pass retires a committed relay, an orphan whose record is lost and a settled pending record.
func TestRelayStoreRetiresWhatAHelperLeft(t *testing.T) {
	store := testStore(t)
	relays := testRelays(t, store)
	committed, lost, pending := uniqueOwner(t), uniqueOwner(t), uniqueOwner(t)
	running := crashHelper(t, store, committed, helperStart)
	orphan := crashHelper(t, store, lost, helperStart)
	if err := os.Remove(store.path(lost)); err != nil {
		t.Fatal(err)
	}
	crashHelper(t, store, pending, helperReserve)
	settled := time.Now().Add(-time.Minute)
	if err := os.Chtimes(store.path(pending), settled, settled); err != nil {
		t.Fatal(err)
	}
	if err := relays.RetireAll(testContext(t)); err != nil {
		t.Fatal(err)
	}
	requireGone(t, running)
	requireGone(t, orphan)
	if entries, err := os.ReadDir(store.dir); err != nil || len(entries) != 0 {
		t.Fatalf("store left: %v %v", entries, err)
	}
}

// What the pass cannot prove empty stays as found, and the other slots are still retired. A record dated
// ahead stays young after the wait.
func TestRelayStoreKeepsWhatItCannotProve(t *testing.T) {
	store := testStore(t)
	relays := testRelays(t, store)
	young, corrupt, lost := uniqueOwner(t), uniqueOwner(t), uniqueOwner(t)
	crashHelper(t, store, young, helperReserve)
	relays.settle = 200 * time.Millisecond
	ahead := time.Now().Add(time.Hour)
	if err := os.Chtimes(store.path(young), ahead, ahead); err != nil {
		t.Fatal(err)
	}
	writeStoreFile(t, store.path(corrupt), "{")
	stray := filepath.Join(store.dir, "notes.txt")
	writeStoreFile(t, stray, "")
	notFile := filepath.Join(store.dir, ".egresslab-record-2.tmp")
	if err := os.Mkdir(notFile, 0o700); err != nil {
		t.Fatal(err)
	}
	orphan := crashHelper(t, store, lost, helperStart)
	if err := os.Remove(store.path(lost)); err != nil {
		t.Fatal(err)
	}
	err := relays.RetireAll(testContext(t))
	if !errors.Is(err, ErrTransportRetirementUnconfirmed) || !errors.Is(err, ErrRecordLive) ||
		!errors.Is(err, ErrRecordInvalid) {
		t.Fatalf("got %v", err)
	}
	for _, name := range []string{young.LabNamespace, corrupt.LabNamespace, "notes.txt", ".egresslab-record-2.tmp"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("%s not reported: %v", name, err)
		}
	}
	requireGone(t, orphan)
	for _, path := range []string{store.path(young), store.path(corrupt), stray, notFile} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}
