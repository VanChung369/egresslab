//go:build linux

package transport

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testRelays scans the test's own account, shared with its other processes, as managedFor does.
func testRelays(t *testing.T, store processStore) *RelayStore {
	t.Helper()
	relays := &RelayStore{store: store, scan: slotScan{uid: uint32(os.Getuid()), gid: uint32(os.Getgid()), shared: true}}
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
	if _, err := OpenRelayStore(missing, testDedicatedUID, testDedicatedGID); !errors.Is(err, ErrStoreNotInitialized) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("open created the folder")
	}
	store := testStore(t)
	for _, ids := range [][2]uint32{{0, testDedicatedGID}, {testDedicatedUID, 0}, {unsetChildID, testDedicatedGID}} {
		if _, err := OpenRelayStore(store.dir, ids[0], ids[1]); !errors.Is(err, ErrInvalidOwner) {
			t.Errorf("%v: %v", ids, err)
		}
	}
	relays, err := OpenRelayStore(store.dir, testDedicatedUID, testDedicatedGID)
	if err != nil {
		t.Fatal(err)
	}
	relays.store.close()
	if relays.scan != (slotScan{uid: testDedicatedUID, gid: testDedicatedGID}) {
		t.Fatalf("scan %+v", relays.scan)
	}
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

// An untagged process of the account fails the pass, and an adopting stop, before any slot is touched,
// even a pending record whose writer crashed.
func TestRelayStoreHoldsEverySlotForAnUntaggedProcess(t *testing.T) {
	store, owner := testStore(t), uniqueOwner(t)
	crashed := store
	crashed.writer.BootID = testOtherBootID
	if err := crashed.reserve(owner, testStoreExecutable); err != nil {
		t.Fatal(err)
	}
	dir := fakeProcess(t, fakeProc(t), fakeStat('S', fakeStart))
	writeProcFile(t, filepath.Join(dir, "status"), fmt.Sprintf("Uid:\t%d\t%d\t%d\t%d\nGid:\t0\t0\t0\t0\nThreads:\t1\n",
		testDedicatedUID, testDedicatedUID, testDedicatedUID, testDedicatedUID))
	writeProcFile(t, filepath.Join(dir, "environ"), "A=1\x00")
	relays := &RelayStore{store: store, scan: slotScan{uid: testDedicatedUID, gid: testDedicatedGID}}
	err := relays.RetireAll(testContext(t))
	if !errors.Is(err, ErrTransportRetirementUnconfirmed) || !errors.Is(err, ErrProcessIdentity) {
		t.Fatalf("got %v", err)
	}
	p := &managedProcess{binding: Binding{owner: owner}, store: store, scan: relays.scan, adopted: true}
	if err := Retire(testContext(t), p, owner); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("adopting stop: %v", err)
	}
	if _, found, err := store.load(owner); !found || err != nil {
		t.Fatalf("record: %v %v", found, err)
	}
}

// One pass retires a committed relay, an orphan whose record is lost, and pending records whose writer
// crashed, one with a started child.
func TestRelayStoreRetiresWhatAHelperLeft(t *testing.T) {
	store := testStore(t)
	relays := testRelays(t, store)
	committed, lost, pending, started := uniqueOwner(t), uniqueOwner(t), uniqueOwner(t), uniqueOwner(t)
	running := crashHelper(t, store, committed, helperStart)
	orphan := crashHelper(t, store, lost, helperStart)
	if err := os.Remove(store.path(lost)); err != nil {
		t.Fatal(err)
	}
	crashHelper(t, store, pending, helperReserve)
	uncommitted := crashHelper(t, store, started, helperUncommitted)
	if err := relays.RetireAll(testContext(t)); err != nil {
		t.Fatal(err)
	}
	requireGone(t, running)
	requireGone(t, orphan)
	requireGone(t, uncommitted)
	if entries, err := os.ReadDir(store.dir); err != nil || len(entries) != 0 {
		t.Fatalf("store left: %v %v", entries, err)
	}
}

// What the pass cannot prove empty stays as found, and the other slots are still retired. A pending
// record a year old whose writer still runs is kept: age proves nothing.
func TestRelayStoreKeepsWhatItCannotProve(t *testing.T) {
	store := testStore(t)
	relays := testRelays(t, store)
	young, corrupt, lost := uniqueOwner(t), uniqueOwner(t), uniqueOwner(t)
	if err := store.reserve(young, testStoreExecutable); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(-1, 0, 0)
	if err := os.Chtimes(store.path(young), old, old); err != nil {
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
