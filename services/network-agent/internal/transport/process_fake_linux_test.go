//go:build linux

package transport

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const (
	fakeBootID = "11111111-1111-4111-8111-111111111111"
	fakePID    = 1<<22 + 42 // above the kernel's PID limit, so kill(2) never finds it
	fakeStart  = 777
)

// fakeProc points procRoot and bootIDPath at a temporary tree for the test's duration.
func fakeProc(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	boot := filepath.Join(root, "boot_id")
	if err := os.WriteFile(boot, []byte(fakeBootID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldRoot, oldBoot := procRoot, bootIDPath
	procRoot, bootIDPath = root, boot
	t.Cleanup(func() { procRoot, bootIDPath = oldRoot, oldBoot })
	return root
}

func fakeStat(state byte, start uint64) string {
	return fmt.Sprintf("%d (fake (x)) %c %s%d\n", fakePID, state, strings.Repeat("0 ", 18), start)
}

// fakeProcess writes /proc/<pid> with stat, and with exe and status unless they are named in missing.
func fakeProcess(t *testing.T, root, stat string, missing ...string) string {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(fakePID))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"stat": stat, "exe": "binary", "status": "Name:\tfake\n"} {
		if !slices.Contains(missing, name) {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func fakeRecord(boot string, start uint64) ProcessRecord {
	return ProcessRecord{
		Owner:      testOwner(),
		Process:    ProcessIdentity{BootID: boot, PID: fakePID, StartTime: start},
		Executable: FileIdentity{Device: 1, Inode: 2},
	}
}

func replaceWithDir(t *testing.T, path string) {
	t.Helper()
	if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o755)); err != nil {
		t.Fatal(err)
	}
}

func TestClassifyProcessStates(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(t *testing.T, root string)
		boot  string
		want  ResourceState
	}{
		"present":            {func(t *testing.T, root string) { fakeProcess(t, root, fakeStat('S', fakeStart)) }, fakeBootID, ResourcesPresent},
		"unreaped zombie":    {func(t *testing.T, root string) { fakeProcess(t, root, fakeStat('Z', fakeStart), "exe", "status") }, fakeBootID, ResourcesPresent},
		"executable hidden":  {func(t *testing.T, root string) { fakeProcess(t, root, fakeStat('S', fakeStart), "exe") }, fakeBootID, ResourcesPresent},
		"reused PID":         {func(t *testing.T, root string) { fakeProcess(t, root, fakeStat('S', fakeStart+1)) }, fakeBootID, ResourcesAbsent},
		"another boot":       {func(t *testing.T, root string) { fakeProcess(t, root, fakeStat('S', fakeStart)) }, testOtherBootID, ResourcesAbsent},
		"no such PID":        {func(*testing.T, string) {}, fakeBootID, ResourcesAbsent},
		"invalid stat":       {func(t *testing.T, root string) { fakeProcess(t, root, "4242 fake S 1 2\n") }, fakeBootID, ResourcesUnknown},
		"unreadable stat":    {func(t *testing.T, root string) { replaceWithDir(t, filepath.Join(fakeProcess(t, root, ""), "stat")) }, fakeBootID, ResourcesUnknown},
		"unreadable boot ID": {func(t *testing.T, root string) { replaceWithDir(t, bootIDPath) }, fakeBootID, ResourcesUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			root := fakeProc(t)
			tc.setup(t, root)
			if got := classifyProcess(fakeRecord(tc.boot, fakeStart)); got != tc.want {
				t.Fatalf("classified %d, want %d", got, tc.want)
			}
		})
	}
}

// An exiting process's exe link dangles (ENOENT) while the process is still there.
func TestInspectProcessNeverTakesAnUnreadableFileAsGone(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, dir string){
		"exe dangling": func(t *testing.T, dir string) {
			if err := errors.Join(os.Remove(filepath.Join(dir, "exe")), os.Symlink("missing", filepath.Join(dir, "exe"))); err != nil {
				t.Fatal(err)
			}
		},
		"status unreadable": func(t *testing.T, dir string) { replaceWithDir(t, filepath.Join(dir, "status")) },
		"status missing":    func(t *testing.T, dir string) { _ = os.Remove(filepath.Join(dir, "status")) },
	} {
		root := fakeProc(t)
		damage(t, fakeProcess(t, root, fakeStat('S', fakeStart)))
		record := fakeRecord(fakeBootID, fakeStart)
		if _, err := inspectProcess(record.Process); !errors.Is(err, ErrProcessIdentity) {
			t.Errorf("%s: %v", name, err)
		}
		if executed, err := verifyProcess(record, testDedicatedUID, testDedicatedGID); executed || err == nil {
			t.Errorf("%s: verified %v (%v)", name, executed, err)
		}
		if state := classifyProcess(record); state != ResourcesPresent {
			t.Errorf("%s: classified %d", name, state)
		}
	}
}

func TestConfirmProcessSecondRead(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, stat string)
		want   error
	}{
		"unchanged":   {func(*testing.T, string) {}, nil},
		"unreadable":  {func(t *testing.T, stat string) { replaceWithDir(t, stat) }, ErrProcessIdentity},
		"invalid":     {func(t *testing.T, stat string) { writeProcFile(t, stat, "garbage") }, ErrProcessIdentity},
		"other start": {func(t *testing.T, stat string) { writeProcFile(t, stat, fakeStat('S', fakeStart+1)) }, errProcessGone},
		"gone":        {func(t *testing.T, stat string) { _ = os.Remove(stat) }, errProcessGone},
	} {
		t.Run(name, func(t *testing.T) {
			root := fakeProc(t)
			dir := fakeProcess(t, root, fakeStat('S', fakeStart))
			fd, _, err := locateProcess(fakeRecord(fakeBootID, fakeStart).Process)
			if err != nil {
				t.Fatal(err)
			}
			defer syscall.Close(fd)
			tc.change(t, filepath.Join(dir, "stat"))
			if err := confirmProcess(fd, fakeStart); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

// hidepid hides /proc/<pid> of a process kill(2) still finds.
func TestClassifyProcessHiddenIsUnknown(t *testing.T) {
	fakeProc(t)
	record := fakeRecord(fakeBootID, fakeStart)
	record.Process.PID = os.Getpid()
	if state := classifyProcess(record); state != ResourcesUnknown {
		t.Fatalf("classified %d", state)
	}
}

func writeProcFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}
