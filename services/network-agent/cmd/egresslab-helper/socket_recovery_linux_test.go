//go:build linux

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func listenSocket(t *testing.T, path string) *net.UnixListener {
	t.Helper()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := os.Chmod(path, helperSocketMode); err != nil {
		t.Fatal(err)
	}
	return listener
}

func staleSocket(t *testing.T, path string) {
	t.Helper()
	if err := listenSocket(t, path).Close(); err != nil {
		t.Fatal(err)
	}
}

func socketDir(t *testing.T, root string) string {
	t.Helper()
	dir := filepath.Join(root, "run", "egresslab")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newSocketRecovery(t *testing.T) socketRecovery {
	t.Helper()
	root := shortTempDir(t)
	return socketRecovery{
		root: root, path: filepath.Join(socketDir(t, root), "helper.sock"), owner: uint32(os.Geteuid()),
		requireEmpty: func(context.Context) error { return nil }, dial: dialHelperSocket,
	}
}

func requireSocketKept(t *testing.T, path string, removed bool, err error) {
	t.Helper()
	if err == nil || removed {
		t.Fatalf("recovery accepted: removed %v, %v", removed, err)
	}
	if _, statErr := os.Lstat(path); statErr != nil {
		t.Fatalf("refused recovery removed the path: %v", statErr)
	}
}

func refusedDial(context.Context, string) (net.Conn, error) {
	return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
}

func TestRecoverStaleSocket(t *testing.T) {
	r := newSocketRecovery(t)
	listener := listenSocket(t, r.path)
	defer listener.Close()

	removed, err := r.recover(t.Context())
	if !errors.Is(err, errHelperSocketListening) {
		t.Fatalf("listening socket: %v", err)
	}
	requireSocketKept(t, r.path, removed, err)

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	if removed, err := r.recover(t.Context()); err != nil || !removed {
		t.Fatalf("stale socket: removed %v, %v", removed, err)
	}
	if _, err := os.Lstat(r.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale socket still exists: %v", err)
	}

	r.requireEmpty = func(context.Context) error {
		t.Fatal("scanned for an absent socket")
		return nil
	}
	if removed, err := r.recover(t.Context()); err != nil || removed {
		t.Fatalf("absent socket: removed %v, %v", removed, err)
	}
}

func TestSocketRecoveryRefusesUnsafePaths(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *socketRecovery)
	}{
		{"symlink to a stale socket", func(t *testing.T, r *socketRecovery) {
			target := filepath.Join(filepath.Dir(r.path), "real.sock")
			staleSocket(t, target)
			if err := os.Symlink(target, r.path); err != nil {
				t.Fatal(err)
			}
		}},
		{"regular file", func(t *testing.T, r *socketRecovery) {
			writeFile(t, r.path, nil, helperSocketMode)
		}},
		{"world-writable socket", func(t *testing.T, r *socketRecovery) {
			staleSocket(t, r.path)
			if err := os.Chmod(r.path, 0o666); err != nil {
				t.Fatal(err)
			}
		}},
		{"socket never given its mode", func(t *testing.T, r *socketRecovery) {
			staleSocket(t, r.path)
			if err := os.Chmod(r.path, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"hard-linked socket", func(t *testing.T, r *socketRecovery) {
			staleSocket(t, r.path)
			if err := os.Link(r.path, r.path+".link"); err != nil {
				t.Fatal(err)
			}
		}},
		{"another owner", func(t *testing.T, r *socketRecovery) {
			staleSocket(t, r.path)
			r.owner++
		}},
		{"group-writable directory", func(t *testing.T, r *socketRecovery) {
			staleSocket(t, r.path)
			if err := os.Chmod(filepath.Dir(r.path), 0o770); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSocketRecovery(t)
			tc.setup(t, &r)
			r.requireEmpty = func(context.Context) error {
				t.Fatal("scanned for an unsafe path")
				return nil
			}
			r.dial = func(context.Context, string) (net.Conn, error) {
				t.Fatal("dialed an unsafe path")
				return nil, nil
			}

			removed, err := r.recover(t.Context())
			requireSocketKept(t, r.path, removed, err)
		})
	}

	r := newSocketRecovery(t)
	staleSocket(t, r.path)
	info, err := os.Lstat(r.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateRecoverySocket(info, r.owner+1); !errors.Is(err, errHelperSocketUnsafe) {
		t.Fatalf("socket of another owner: %v", err)
	}
}

func TestSocketRecoveryNeedsProofOfStaleness(t *testing.T) {
	for _, tc := range []struct {
		name string
		dial func(t *testing.T, r socketRecovery, cancel context.CancelFunc) (net.Conn, error)
	}{
		{"permission denied", func(*testing.T, socketRecovery, context.CancelFunc) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.EACCES)}
		}},
		{"full backlog", func(*testing.T, socketRecovery, context.CancelFunc) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.EAGAIN)}
		}},
		{"timeout", func(*testing.T, socketRecovery, context.CancelFunc) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.ErrDeadlineExceeded}
		}},
		{"canceled after a refused dial", func(t *testing.T, r socketRecovery, cancel context.CancelFunc) (net.Conn, error) {
			cancel()
			return refusedDial(t.Context(), r.path)
		}},
		{"socket replaced during the dial", func(t *testing.T, r socketRecovery, _ context.CancelFunc) (net.Conn, error) {
			if err := os.Remove(r.path); err != nil {
				t.Fatal(err)
			}
			staleSocket(t, r.path)
			return refusedDial(t.Context(), r.path)
		}},
		{"socket renamed over during the dial", func(t *testing.T, r socketRecovery, _ context.CancelFunc) (net.Conn, error) {
			replacement := r.path + ".new"
			staleSocket(t, replacement)
			if err := os.Rename(replacement, r.path); err != nil {
				t.Fatal(err)
			}
			return refusedDial(t.Context(), r.path)
		}},
		{"socket made unsafe during the dial", func(t *testing.T, r socketRecovery, _ context.CancelFunc) (net.Conn, error) {
			if err := os.Chmod(r.path, 0o666); err != nil {
				t.Fatal(err)
			}
			return refusedDial(t.Context(), r.path)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSocketRecovery(t)
			staleSocket(t, r.path)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.dial = func(context.Context, string) (net.Conn, error) { return tc.dial(t, r, cancel) }

			removed, err := r.recover(ctx)
			requireSocketKept(t, r.path, removed, err)
		})
	}

	t.Run("lab resources remain", func(t *testing.T) {
		r := newSocketRecovery(t)
		staleSocket(t, r.path)
		for _, scanErr := range []error{errors.New("recovery required: 1 lab resources remain"), errors.New("nft list tables: exit status 1")} {
			r.requireEmpty = func(context.Context) error { return scanErr }
			r.dial = func(context.Context, string) (net.Conn, error) {
				t.Fatal("dialed with lab resources unproven")
				return nil, nil
			}
			removed, err := r.recover(t.Context())
			if !errors.Is(err, scanErr) {
				t.Fatalf("scan result lost: %v", err)
			}
			requireSocketKept(t, r.path, removed, err)
		}
	})
}

func TestSocketRecoveryHoldsTheMaintenanceLockExclusively(t *testing.T) {
	root, bin := writeInstalledRuntime(t)
	owner := uint32(os.Geteuid())
	executable := filepath.Join(bin, "egresslab-helper")
	r := socketRecovery{
		root: root, executable: executable, path: filepath.Join(socketDir(t, root), "helper.sock"), owner: owner,
		requireEmpty: func(context.Context) error { return nil }, dial: dialHelperSocket,
	}
	staleSocket(t, r.path)

	first, err := lockRuntimeInstallation(root, executable, owner, true)
	if err != nil {
		t.Fatal(err)
	}
	second, err := lockRuntimeInstallation(root, executable, owner, true)
	if err != nil {
		t.Fatalf("two helpers could not share the lock: %v", err)
	}

	removed, err := r.run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "lock unavailable") {
		t.Fatalf("recovery under a running helper: %v", err)
	}
	requireSocketKept(t, r.path, removed, err)

	_ = first.Close()
	_ = second.Close()

	exclusive, err := lockRuntimeInstallationMode(root, executable, owner, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if helper, err := lockRuntimeInstallation(root, executable, owner, true); err == nil {
		_ = helper.Close()
		t.Fatal("a helper started during socket recovery")
	}
	removed, err = r.run(t.Context())
	requireSocketKept(t, r.path, removed, err)
	_ = exclusive.Close()

	if removed, err := r.run(t.Context()); err != nil || !removed {
		t.Fatalf("stale socket: removed %v, %v", removed, err)
	}
	helper, err := lockRuntimeInstallation(root, executable, owner, true)
	if err != nil {
		t.Fatalf("recovery kept the lock: %v", err)
	}
	_ = helper.Close()
}

func TestSocketRecoveryNeedsAVerifiedInstallation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(t *testing.T, root, bin string) string
	}{
		{"no receipt", func(t *testing.T, root, bin string) string {
			if err := os.Remove(filepath.Join(root, installationFile)); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(bin, "egresslab-helper")
		}},
		{"changed binary", func(t *testing.T, root, bin string) string {
			writeFile(t, filepath.Join(bin, "egresslab-probe"), []byte("other probe"), 0o755)
			return filepath.Join(bin, "egresslab-helper")
		}},
		{"not the installed helper", func(t *testing.T, root, bin string) string {
			return filepath.Join(bin, "egresslab-agent")
		}},
		{"interrupted installation", func(t *testing.T, root, bin string) string {
			writeFile(t, filepath.Join(root, maintenanceDirectory, "transaction.json"), nil, 0o600)
			return filepath.Join(bin, "egresslab-helper")
		}},
		{"interrupted uninstall", func(t *testing.T, root, bin string) string {
			writeFile(t, filepath.Join(root, uninstallMarker), nil, 0o644)
			return filepath.Join(bin, "egresslab-helper")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bin := writeInstalledRuntime(t)
			r := socketRecovery{
				root: root, executable: tc.damage(t, root, bin), path: filepath.Join(socketDir(t, root), "helper.sock"),
				owner: uint32(os.Geteuid()), dial: dialHelperSocket,
				requireEmpty: func(context.Context) error {
					t.Fatal("scanned an unverified installation")
					return nil
				},
			}
			staleSocket(t, r.path)

			removed, err := r.run(t.Context())
			requireSocketKept(t, r.path, removed, err)
		})
	}
}
