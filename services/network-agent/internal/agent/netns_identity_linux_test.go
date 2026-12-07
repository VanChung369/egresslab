//go:build linux

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	path := filepath.Join(t.TempDir(), "netns")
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
