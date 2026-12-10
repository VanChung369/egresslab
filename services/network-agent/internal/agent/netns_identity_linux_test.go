//go:build linux

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The production manager reads identities from the kernel; building it touches no namespace.
func TestNetNSLabManagerUsesKernelIdentity(t *testing.T) {
	m, err := NewNetNSLabManager()
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := m.identity.(kernelNetNSIdentity); !ok || m.retireWait <= 0 || m.ids == nil || m.retiring == nil {
		t.Fatalf("manager identity %T", m.identity)
	}
}

func TestNamespaceDirectoryLock(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(namespaceLockTestDir(t), "netns")
	unlock, err := lockNamespaceDirectory(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if unlock != nil {
			unlock()
		}
	})

	if release, err := lockNamespaceDirectory(ctx, path); !errors.Is(err, ErrNetNSBusy) {
		if release != nil {
			release()
		}
		t.Fatalf("second owner acquired the lock: %v", err)
	}

	unlock()
	unlock, err = lockNamespaceDirectory(ctx, path)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
}

func namespaceLockTestDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// testing creates its numbered child with permissions subject to the caller's umask.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestNamespaceDirectoryLockRejectsUnsafeParents(t *testing.T) {
	ctx := context.Background()
	root := namespaceLockTestDir(t)
	for _, symlink := range []bool{false, true} {
		parent := filepath.Join(root, "writable")
		if symlink {
			parent = filepath.Join(root, "linked")
			if err := os.Symlink(root, parent); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(parent, 0o777); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(parent, "netns")
		unlock, err := lockNamespaceDirectory(ctx, path)
		if unlock != nil {
			unlock()
		}
		if !errors.Is(err, ErrNetNSStateUncertain) {
			t.Fatalf("unsafe parent %s was accepted: %v", parent, err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("lock touched an unsafe parent: %v", err)
		}
	}
}

func TestPinnedIPSeparatesJSONAndStderr(t *testing.T) {
	fd, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	script := filepath.Join(t.TempDir(), "nsenter")
	// System tools get a fixed environment, so the stub's exit status is written into it.
	stub := func(exit string) {
		text := "#!/bin/sh\nprintf '[]\\n'\nprintf 'warning from ip\\n' >&2\nexit " + exit + "\n"
		if err := os.WriteFile(script, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	k := kernelNetNSIdentity{nsenter: script}
	stub("0")
	out, err := k.runIP(context.Background(), fd, "-j", "link", "show")
	if err != nil || string(out) != "[]\n" {
		t.Fatalf("JSON output: %q, %v", out, err)
	}
	stub("1")
	if _, err := k.runIP(context.Background(), fd, "-j", "link", "show"); err == nil || !strings.Contains(err.Error(), "warning from ip") {
		t.Fatalf("failed ip command lost its stderr: %v", err)
	}
}

func TestNetNSRollbackAfterAttachRealKernel(t *testing.T) {
	requireDisposableKernel(t)
	m, err := NewNetNSLabManager()
	if err != nil {
		t.Fatal(err)
	}
	name, err := generateLabName()
	if err != nil {
		t.Fatal(err)
	}
	m.makeName = func() (string, error) { return name, nil }
	creator := m.identity.(kernelNetNSIdentity)
	realIP := shellQuote(creator.ip)
	creator.ip = filepath.Join(t.TempDir(), "ip")
	script := `#!/bin/sh
set -eu
if [ "$1" = netns ] && [ "$2" = attach ]; then
    ` + realIP + ` "$@"
    exit 42
fi
exec ` + realIP + ` "$@"
`
	if err := os.WriteFile(creator.ip, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m.createNamed = creator.create
	if _, err := m.Create(context.Background()); !errors.Is(err, ErrNetNSCreateRolledBack) || !strings.Contains(err.Error(), "exit status 42") {
		t.Fatalf("expected rollback after real attach took effect: %v", err)
	}
	if present, err := namespaceExists(name); present || err != nil {
		t.Fatalf("namespace after rollback: present=%t, err=%v", present, err)
	}
	if _, found, err := m.markers.read(name); found || err != nil || len(m.owned) != 0 || len(m.ids) != 0 || len(m.retiring) != 0 {
		t.Fatalf("ownership after rollback: marker=%t, err=%v, owned=%v, ids=%v, retiring=%v", found, err, m.owned, m.ids, m.retiring)
	}
}

func TestNetNSRetirementRealKernel(t *testing.T) {
	requireDisposableKernel(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	m, err := NewNetNSLabManager()
	if err != nil {
		t.Fatal(err)
	}

	unpublished, err := generateLabName()
	if err != nil {
		t.Fatal(err)
	}
	refusal := errors.New("test marker write failed")
	creator := m.identity.(kernelNetNSIdentity)
	_, err = creator.create(ctx, unpublished, func(id netnsIdentity) error {
		if !id.valid() {
			t.Fatal("identity not established before the marker write")
		}
		if present, err := namespaceExists(unpublished); err != nil || present {
			t.Fatalf("name published before identity was recorded: %t, %v", present, err)
		}
		return refusal
	})
	if !errors.Is(err, refusal) {
		t.Fatalf("expected marker write failure: %v", err)
	}
	if present, err := namespaceExists(unpublished); err != nil || present {
		t.Fatalf("name published after marker write failed: %t, %v", present, err)
	}

	name, err := m.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}

	settled := false
	t.Cleanup(func() {
		if !settled {
			// The namespace descriptor has closed by the time cleanup runs.
			if err := m.Delete(context.Background(), name); err != nil {
				t.Errorf("delete test namespace: %v", err)
			}
		}
	})

	holder, err := os.Open(filepath.Join(netNSRunDir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()

	id := m.ids[name]
	t.Logf("recorded namespace inode %d, nsid %d", id.Ino, id.NSID)
	if err := assignNSID(int(holder.Fd())); err != nil {
		t.Fatalf("reassign existing nsid: %v", err)
	}
	checkClosingTCPCommand(t, ctx, creator, name, id)

	if err := m.Delete(ctx, name); !errors.Is(err, ErrNetNSStateUncertain) {
		t.Fatalf("delete with a held descriptor: %v", err)
	}
	if present, err := namespaceExists(name); present || err != nil {
		t.Fatalf("namespace name still present: %t, %v", present, err)
	}
	if m.retiring[name] != id {
		t.Fatal("namespace identity was not retained after unlink")
	}
	marker, present, err := m.markers.read(name)
	if err != nil || !present || marker.Identity == nil || *marker.Identity != id {
		t.Fatalf("ownership marker while descriptor is held: present=%t, err=%v", present, err)
	}

	released := time.Now()
	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	err = m.awaitSettledLocked(ctx, name)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	settled = true
	if _, err := os.Stat(m.markers.path(name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ownership marker after retirement: %v", err)
	}
	t.Logf("retired after descriptor closed in %s", time.Since(released))
}

func checkClosingTCPCommand(t *testing.T, ctx context.Context, identity kernelNetNSIdentity, name string, id netnsIdentity) {
	t.Helper()
	dir := t.TempDir()
	called := filepath.Join(dir, "ss-called")
	realNsenter := shellQuote(identity.nsenter)
	identity.nsenter = filepath.Join(dir, "nsenter")
	script := `#!/bin/sh
set -eu
test "$1" = --net=/proc/self/fd/3
test "$2" = --
test "$(stat -Lc %i /proc/self/fd/3)" = ` + strconv.FormatUint(id.Ino, 10) + `
if [ "${3##*/}" = ss ]; then
    shift 3
    test "$#" -eq 5
    test "$*" = '-K4tnH state fin-wait-1 state last-ack'
    touch ` + shellQuote(called) + `
    exit
fi
exec ` + realNsenter + ` "$@"
`
	if err := os.WriteFile(identity.nsenter, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wrong := id
	wrong.Token = "egresslab-" + strings.Repeat("0", 32)
	if wrong.Token == id.Token {
		wrong.Token = "egresslab-" + strings.Repeat("1", 32)
	}
	if err := identity.abortClosingTCP(ctx, name, wrong); !errors.Is(err, ErrNetNSStateUncertain) {
		t.Fatalf("socket cleanup accepted a mismatched token: %v", err)
	}
	if _, err := os.Stat(called); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket cleanup ran for a mismatched token: %v", err)
	}
	if err := identity.abortClosingTCP(ctx, name, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(called); err != nil {
		t.Fatalf("socket cleanup did not run for the recorded namespace: %v", err)
	}
}

// shellQuote: system tools get a fixed environment, so a stub's values are written into its text.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
