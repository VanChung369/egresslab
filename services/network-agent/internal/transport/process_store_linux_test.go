//go:build linux

package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testOtherBootID = "00000000-0000-4000-8000-000000000000"

var testStoreExecutable = FileIdentity{Device: 1, Inode: 2}

// initProcessStore stands in for provisioning, which alone creates the folder.
func initProcessStore(dir string) (processStore, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return processStore{}, ErrRecordInvalid
	}
	if err := os.Mkdir(dir, recordDirMode); err != nil {
		return processStore{}, errors.Join(ErrRecordInvalid, err)
	}
	return openProcessStore(dir)
}

func testStore(t *testing.T) processStore {
	t.Helper()
	store, err := initProcessStore(filepath.Join(t.TempDir(), "records"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.close() })
	return store
}

func liveRecord(t *testing.T, owner Owner) ProcessRecord {
	t.Helper()
	self, err := captureProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	return ProcessRecord{Owner: owner, Process: self, Executable: testStoreExecutable}
}

func goneRecord(t *testing.T, owner Owner) ProcessRecord {
	record := liveRecord(t, owner)
	record.Process.BootID = testOtherBootID
	return record
}

func requireState(t *testing.T, store processStore, owner Owner, want ResourceState) {
	t.Helper()
	if got := store.inspect(owner); got.State != want || got.Owner != owner {
		t.Fatalf("inspect %+v, want state %d", got, want)
	}
}

func TestProcessStoreLiveChild(t *testing.T) {
	store, owner := testStore(t), testOwner()
	if err := store.reserve(owner, testStoreExecutable); err != nil {
		t.Fatal(err)
	}
	if err := store.reserve(owner, testStoreExecutable); !errors.Is(err, ErrRecordExists) {
		t.Fatalf("second reserve: %v", err)
	}
	requireState(t, store, owner, ResourcesUnknown)

	live := liveRecord(t, owner)
	if err := store.commit(live); err != nil {
		t.Fatal(err)
	}
	if stored, found, err := store.load(owner); err != nil || !found || stored.record() != live {
		t.Fatalf("load %+v %v %v", stored, found, err)
	}
	requireState(t, store, owner, ResourcesPresent)
	if err := store.clear(owner); !errors.Is(err, ErrRecordLive) {
		t.Fatalf("cleared a live child's record: %v", err)
	}
	if err := store.commit(goneRecord(t, owner)); !errors.Is(err, ErrRecordInvalid) {
		t.Fatalf("committed over a running record: %v", err)
	}
	if err := store.abandon(owner); !errors.Is(err, ErrRecordLive) {
		t.Fatalf("abandoned a running record: %v", err)
	}
}

func TestProcessStoreGoneChild(t *testing.T) {
	store, owner := testStore(t), testOwner()
	if err := errors.Join(store.reserve(owner, testStoreExecutable), store.commit(goneRecord(t, owner))); err != nil {
		t.Fatal(err)
	}
	requireState(t, store, owner, ResourcesAbsent)
	if err := store.clear(owner); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(store.path(owner)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("record left: %v", err)
	}
	requireState(t, store, owner, ResourcesAbsent)
}

func TestProcessStoreValidEmptyDirectoryIsAbsent(t *testing.T) {
	store := testStore(t)
	opened, err := openProcessStore(store.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.close()
	requireState(t, opened, testOwner(), ResourcesAbsent)
	if _, err := initProcessStore(store.dir); err == nil {
		t.Fatal("init reused an existing folder")
	}
}

func TestProcessStoreMissingDirectoryIsUnknown(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "records")
	if _, err := openProcessStore(dir); !errors.Is(err, ErrStoreNotInitialized) {
		t.Fatalf("open: %v", err)
	}
	requireState(t, processStore{recordFolder: recordFolder{dir: dir}}, testOwner(), ResourcesUnknown)
}

// The store holds its folder: renamed, replaced by an empty folder of the right owner and mode, or turned
// into a symlink to the folder itself, it reads Unknown and takes no record.
func TestProcessStoreSwappedDirectoryIsUnknown(t *testing.T) {
	moved := func(t *testing.T, dir string) {
		if err := os.Rename(dir, dir+".moved"); err != nil {
			t.Fatal(err)
		}
	}
	for name, swap := range map[string]func(t *testing.T, dir string){
		"renamed":                 moved,
		"replaced after a rename": func(t *testing.T, dir string) { moved(t, dir); remake(t, dir) },
		"replaced after removal": func(t *testing.T, dir string) {
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			remake(t, dir)
		},
		"a symlink to it": linkedFolder,
	} {
		t.Run(name, func(t *testing.T) {
			store, owner := testStore(t), testOwner()
			requireState(t, store, owner, ResourcesAbsent)
			swap(t, store.dir)
			requireState(t, store, owner, ResourcesUnknown)
			if err := store.reserve(owner, testStoreExecutable); err == nil {
				t.Error("reserved in a swapped folder")
			}
			if entries, err := os.ReadDir(store.dir); err == nil && len(entries) > 0 {
				t.Errorf("written to the swapped folder: %v", entries)
			}
		})
	}
}

// A folder swapped while a record is written fails the write, even one already linked into place.
func TestProcessStoreSwappedDuringAWrite(t *testing.T) {
	store, owner := testStore(t), testOwner()
	swapAfter := func(tmp, path string) error {
		return errors.Join(os.Link(tmp, path), os.Rename(store.dir, store.dir+".moved"), os.Mkdir(store.dir, recordDirMode))
	}
	data, err := json.Marshal(storeRecord(ProcessRecord{Owner: owner, Executable: testStoreExecutable}, store.writer))
	if err != nil {
		t.Fatal(err)
	}
	if err := publishRecordFile(store.recordFolder, store.path(owner), data, swapAfter); !errors.Is(err, ErrRecordInvalid) {
		t.Fatalf("write into a swapped folder: %v", err)
	}
	requireState(t, store, owner, ResourcesUnknown)
}

// remake puts a valid empty folder at dir; the store's held folder keeps its inode number from reuse.
func remake(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(dir, recordDirMode); err != nil {
		t.Fatal(err)
	}
	if _, err := checkRecordDir(dir); err != nil {
		t.Fatal(err)
	}
}

func TestProcessStoreRemovedDirectoryIsUnknown(t *testing.T) {
	store, owner := testStore(t), testOwner()
	if err := errors.Join(store.reserve(owner, testStoreExecutable), store.commit(goneRecord(t, owner))); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(store.dir); err != nil {
		t.Fatal(err)
	}
	requireState(t, store, owner, ResourcesUnknown)
	for name, err := range map[string]error{"clear": store.clear(owner), "abandon": store.abandon(owner),
		"reserve": store.reserve(owner, testStoreExecutable)} {
		if err == nil {
			t.Errorf("%s succeeded on a removed store", name)
		}
	}
	if _, err := os.Lstat(store.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("store folder recreated: %v", err)
	}
	if _, err := openProcessStore(store.dir); !errors.Is(err, ErrStoreNotInitialized) {
		t.Fatalf("reopen: %v", err)
	}
}

func TestProcessStoreInvalidDirectoryIsUnknown(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, dir string){
		"open to others": func(t *testing.T, dir string) { chmod(t, dir, 0o755) },
		"a file":         func(t *testing.T, dir string) { replaceWithFile(t, dir) },
		"a symlink":      func(t *testing.T, dir string) { linkedFolder(t, dir) },
		"another owner":  func(t *testing.T, dir string) { chownFolder(t, dir) },
	} {
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			damage(t, store.dir)
			if _, err := openProcessStore(store.dir); !errors.Is(err, ErrRecordInvalid) {
				t.Errorf("open: %v", err)
			}
			requireState(t, store, testOwner(), ResourcesUnknown)
		})
	}
	if _, err := initProcessStore("records"); !errors.Is(err, ErrRecordInvalid) {
		t.Errorf("relative folder: %v", err)
	}
}

func replaceWithFile(t *testing.T, dir string) {
	t.Helper()
	if err := errors.Join(os.Remove(dir), os.WriteFile(dir, nil, recordFileMode)); err != nil {
		t.Fatal(err)
	}
}

func linkedFolder(t *testing.T, dir string) {
	t.Helper()
	target := dir + ".real"
	if err := errors.Join(os.Rename(dir, target), os.Symlink(target, dir)); err != nil {
		t.Fatal(err)
	}
}

func chownFolder(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("changing a folder's owner needs root")
	}
	if err := os.Chown(dir, testOtherID, testOtherID); err != nil {
		t.Fatal(err)
	}
}

func TestProcessStoreAbandonsAFailedStart(t *testing.T) {
	store, owner := testStore(t), testOwner()
	if err := errors.Join(store.reserve(owner, testStoreExecutable), store.abandon(owner),
		store.reserve(owner, testStoreExecutable)); err != nil {
		t.Fatal(err)
	}
}

func TestProcessStoreKeepsAnotherOwnersRecord(t *testing.T) {
	store, owner := testStore(t), testOwner()
	other := owner
	other.Generation = testGenerationPrefix + strings.Repeat("d", 32)
	if err := errors.Join(store.reserve(owner, testStoreExecutable), store.commit(goneRecord(t, owner))); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, store.path(owner))

	if err := store.reserve(other, testStoreExecutable); !errors.Is(err, ErrRecordExists) {
		t.Errorf("reserve over another owner: %v", err)
	}
	if err := store.commit(liveRecord(t, other)); !errors.Is(err, ErrRecordOwner) {
		t.Errorf("commit over another owner: %v", err)
	}
	for name, err := range map[string]error{"clear": store.clear(other), "abandon": store.abandon(other)} {
		if !errors.Is(err, ErrRecordOwner) {
			t.Errorf("%s of another owner's record: %v", name, err)
		}
	}
	requireState(t, store, other, ResourcesUnknown)
	if after := readFile(t, store.path(owner)); string(after) != string(before) {
		t.Fatalf("record changed:\n%s\n%s", before, after)
	}
}

func TestProcessStoreRecordFields(t *testing.T) {
	store, owner := testStore(t), testOwner()
	if err := errors.Join(store.reserve(owner, testStoreExecutable), store.commit(liveRecord(t, owner))); err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(readFile(t, store.path(owner)), &fields); err != nil {
		t.Fatal(err)
	}
	want := []string{"boot_id", "executable_device", "executable_inode", "generation", "lab", "pid", "profile", "role",
		"start_time", "version", "writer_boot_id", "writer_pid", "writer_start_time"}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, want) {
		t.Fatalf("fields %q", got)
	}
}

// A pending record proves nothing by its age: it goes only once its writer is gone, and inspect leaves it
// Unknown even then, since only a retirement scans for the child.
func TestProcessStorePendingRecordNeedsItsWriterGone(t *testing.T) {
	store, owner := testStore(t), testOwner()
	if err := store.reserve(owner, testStoreExecutable); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(-1, 0, 0)
	if err := os.Chtimes(store.path(owner), old, old); err != nil {
		t.Fatal(err)
	}
	if err := store.clear(owner); !errors.Is(err, ErrRecordLive) {
		t.Fatalf("cleared a pending record of a live writer: %v", err)
	}
	requireState(t, store, owner, ResourcesUnknown)
	crashed := store
	crashed.writer.BootID = testOtherBootID
	if err := errors.Join(store.remove(owner), crashed.reserve(owner, testStoreExecutable)); err != nil {
		t.Fatal(err)
	}
	requireState(t, store, owner, ResourcesUnknown)
	if err := store.clear(owner); err != nil {
		t.Fatal(err)
	}
	requireState(t, store, owner, ResourcesAbsent)
}

func TestProcessStoreRefusesUnreadableRecords(t *testing.T) {
	writer := testStore(t).writer
	valid, err := json.Marshal(storeRecord(goneRecord(t, testOwner()), writer))
	if err != nil {
		t.Fatal(err)
	}
	edit := func(change func(*storedRecord)) []byte {
		record := storeRecord(goneRecord(t, testOwner()), writer)
		change(&record)
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	other := testOwner()
	other.LabNamespace = testLabPrefix + strings.Repeat("e", 16)

	for name, tc := range map[string]struct {
		data       []byte
		mode       os.FileMode
		setup      func(t *testing.T, path string)
		folderMode os.FileMode
	}{
		"not JSON":           {data: []byte("{"), mode: recordFileMode},
		"unknown field":      {data: append(slices.Clone(valid[:len(valid)-1]), []byte(`,"secret":"x"}`)...), mode: recordFileMode},
		"repeated key":       {data: append(slices.Clone(valid[:len(valid)-1]), []byte(`,"pid":1}`)...), mode: recordFileMode},
		"trailing data":      {data: append(slices.Clone(valid), []byte(" {}")...), mode: recordFileMode},
		"another version":    {data: edit(func(r *storedRecord) { r.Version++ }), mode: recordFileMode},
		"partial process":    {data: edit(func(r *storedRecord) { r.BootID = "" }), mode: recordFileMode},
		"invalid owner":      {data: edit(func(r *storedRecord) { r.Profile = "x" }), mode: recordFileMode},
		"another slot":       {data: edit(func(r *storedRecord) { r.Lab = other.LabNamespace }), mode: recordFileMode},
		"no executable":      {data: edit(func(r *storedRecord) { r.Device, r.Inode = 0, 0 }), mode: recordFileMode},
		"no writer":          {data: edit(func(r *storedRecord) { r.WriterPID = 0 }), mode: recordFileMode},
		"readable by others": {data: valid, mode: 0o644},
		"oversized":          {data: append(slices.Clone(valid), bytes.Repeat([]byte(" "), maxRecordBytes)...), mode: recordFileMode},
		"open folder":        {data: valid, mode: recordFileMode, folderMode: 0o755},
		"symlink": {setup: func(t *testing.T, path string) {
			target := filepath.Join(filepath.Dir(path), "target.json")
			if err := os.WriteFile(target, valid, recordFileMode); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}},
		"directory": {setup: func(t *testing.T, path string) {
			if err := os.Mkdir(path, recordDirMode); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			store, owner := testStore(t), testOwner()
			path := store.path(owner)
			if tc.setup != nil {
				tc.setup(t, path)
			} else if err := os.WriteFile(path, tc.data, tc.mode); err != nil {
				t.Fatal(err)
			}
			if tc.folderMode != 0 {
				chmod(t, store.dir, tc.folderMode)
			}

			if _, found, err := store.load(owner); !errors.Is(err, ErrRecordInvalid) || found {
				t.Errorf("load: found %v (%v)", found, err)
			}
			requireState(t, store, owner, ResourcesUnknown)
			if err := store.clear(owner); err == nil {
				t.Error("cleared an unreadable record")
			}
			if err := store.reserve(owner, testStoreExecutable); err == nil {
				t.Error("reserved over an unreadable record")
			}
		})
	}
}

func selfTarget(t *testing.T) Executable {
	t.Helper()
	path := selfExecutable(t)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	return Executable{path: path, identity: FileIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}}
}

func TestProcessStoreStart(t *testing.T) {
	store, owner, target := testStore(t), testOwner(), selfTarget(t)
	c, err := store.start(context.Background(), owner, testChildCommand(target.path, childModeWait), target)
	if err != nil {
		t.Fatal(err)
	}
	requireState(t, store, owner, ResourcesPresent)
	if err := c.stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireState(t, store, owner, ResourcesAbsent)
	if err := store.clear(owner); err != nil {
		t.Fatal(err)
	}
}

func TestProcessStoreFailedStartLeavesNoRecord(t *testing.T) {
	store, owner, target := testStore(t), testOwner(), selfTarget(t)
	c, err := store.start(context.Background(), owner, testChildCommand("transport.test", childModeExit), target)
	if !errors.Is(err, ErrChildStart) || c != nil {
		t.Fatalf("started: %v", err)
	}
	if _, err := os.Lstat(store.path(owner)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending record left: %v", err)
	}
}

func TestProcessStoreRollback(t *testing.T) {
	cause := errors.New("commit failed")
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx  context.Context
		want ResourceState
	}{
		"reaped":      {context.Background(), ResourcesAbsent},
		"unconfirmed": {canceled, ResourcesUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			store, owner, target := testStore(t), testOwner(), selfTarget(t)
			if err := store.reserve(owner, target.identity); err != nil {
				t.Fatal(err)
			}
			c := startTestChild(t, testChildCommand(target.path, childModeWait))
			if err := store.rollback(tc.ctx, c, owner, cause); !errors.Is(err, cause) {
				t.Fatalf("rollback: %v", err)
			}
			requireState(t, store, owner, tc.want)
		})
	}
}

func TestProcessStoreCommitRefusals(t *testing.T) {
	store, owner := testStore(t), testOwner()
	if err := store.reserve(owner, testStoreExecutable); err != nil {
		t.Fatal(err)
	}
	otherFile, noProcess := liveRecord(t, owner), liveRecord(t, owner)
	otherFile.Executable.Inode++
	noProcess.Process = ProcessIdentity{}
	for name, record := range map[string]ProcessRecord{"another executable": otherFile, "no process": noProcess} {
		if err := store.commit(record); !errors.Is(err, ErrRecordInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	requireState(t, store, owner, ResourcesUnknown)
}

func TestProcessStoreRefusesAnInvalidOwner(t *testing.T) {
	store, slot := testStore(t), Owner{LabNamespace: testOwner().LabNamespace, Role: testOwner().Role}
	for _, owner := range []Owner{{}, slot} {
		requireState(t, store, owner, ResourcesUnknown)
		for name, err := range map[string]error{"clear": store.clear(owner), "abandon": store.abandon(owner),
			"reserve": store.reserve(owner, testStoreExecutable)} {
			if !errors.Is(err, ErrRecordInvalid) {
				t.Errorf("%v %s: %v", owner, name, err)
			}
		}
	}
	if _, found, err := store.load(slot); found || err != nil {
		t.Fatalf("load of an empty slot: %v %v", found, err)
	}
	// The parent is a valid record folder too, so only the owner check refuses the path.
	if err := os.Chmod(filepath.Dir(store.dir), recordDirMode); err != nil {
		t.Fatal(err)
	}
	outside := Owner{LabNamespace: "../" + filepath.Base(store.dir), Role: slot.Role}
	if _, _, err := store.load(outside); !errors.Is(err, ErrRecordInvalid) {
		t.Fatalf("load outside the store: %v", err)
	}
}
