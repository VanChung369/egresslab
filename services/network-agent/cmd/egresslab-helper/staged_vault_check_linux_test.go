//go:build linux

package main

import (
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const stagedReport = `{"compatible":true,"vault_opened":true,"network_ready":false}`

func stagedCheckAt(root string) stagedVaultCheck {
	owner := uint32(os.Getuid())
	return stagedVaultCheck{
		root:       root,
		owner:      owner,
		executable: filepath.Join(root, "exe"),
		vault: vaultLayout{
			keyDir:  filepath.Join(root, "etc", "egresslab", "vault"),
			dataDir: filepath.Join(root, "var", "lib", "egresslab", "vault"),
			root:    root,
			owner:   owner,
		},
	}
}

func (c stagedVaultCheck) maintenanceLock() string {
	return filepath.Join(c.maintenanceDir(), "maintenance.lock")
}

func (c stagedVaultCheck) candidateDir() string {
	return filepath.Join(c.maintenanceDir(), "staging", "txn-abcd_123", "candidate")
}

// newStagedCheck lays out an installed runtime mid-upgrade: an initialized vault, the maintenance
// lock and a staged candidate, which /proc/self/exe is replaced by a link to.
func newStagedCheck(t *testing.T) stagedVaultCheck {
	t.Helper()

	root := t.TempDir()
	c := stagedCheckAt(root)
	for _, dir := range []string{c.candidateDir(), c.vault.keyDir, c.vault.dataDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"", "etc", "etc/egresslab", "var", "var/lib", "var/lib/egresslab"} {
		chmod(t, filepath.Join(root, dir), 0o755)
	}
	for _, dir := range []string{c.maintenanceDir(), filepath.Dir(filepath.Dir(c.candidateDir())),
		filepath.Dir(c.candidateDir()), c.candidateDir(), c.vault.keyDir, c.vault.dataDir} {
		chmod(t, dir, 0o700)
	}

	helper := filepath.Join(c.candidateDir(), "egresslab-helper")
	writeMode(t, helper, "candidate", 0o755)
	if err := os.Symlink(helper, c.executable); err != nil {
		t.Fatal(err)
	}
	writeMode(t, c.maintenanceLock(), "", 0o600)
	if err := c.vault.initialize(); err != nil {
		t.Fatal(err)
	}

	return c
}

// holdLock stands for the installer: an open file description holding the exclusive lock.
func holdLock(t *testing.T, path string) *os.File {
	t.Helper()

	file, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	return file
}

var inheritedFD int

// inherit gives the check its own descriptor on the same open file description, as a child gets.
// The kernel hands out the lowest free number, so these stay the test's own; the cleanup closes
// what the check left open. They cycle, so -count cannot exhaust the descriptor limit.
func inherit(t *testing.T, file *os.File) string {
	t.Helper()

	fd := 200 + inheritedFD%100
	inheritedFD++
	if err := syscall.Dup3(int(file.Fd()), fd, syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })

	return strconv.Itoa(fd)
}

// requireLockHeld checks the holder kept its exclusive lock and its non-blocking flag.
func requireLockHeld(t *testing.T, holder *os.File, path string) {
	t.Helper()

	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, holder.Fd(), syscall.F_GETFL, 0)
	if errno != 0 || flags&syscall.O_NONBLOCK == 0 {
		t.Fatalf("%s: the holder's descriptor flags changed", path)
	}
	other, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
		t.Fatalf("%s is no longer locked exclusively", path)
	}
}

// runStaged runs the check under held locks; args picks its descriptors, inherited by default.
func runStaged(t *testing.T, c stagedVaultCheck, args func(maintenance, vault *os.File) []string) (string, error) {
	t.Helper()

	maintenance, vault := holdLock(t, c.maintenanceLock()), holdLock(t, c.vault.lockPath())
	defer maintenance.Close()
	defer vault.Close()
	if args == nil {
		args = func(m, v *os.File) []string { return []string{inherit(t, m), inherit(t, v)} }
	}

	before := vaultFiles(t, c.vault)
	var out bytes.Buffer
	err := c.run(args(maintenance, vault), &out)
	if !maps.Equal(before, vaultFiles(t, c.vault)) {
		t.Fatal("the staged check changed the vault")
	}
	requireLockHeld(t, maintenance, c.maintenanceLock())
	requireLockHeld(t, vault, c.vault.lockPath())

	return out.String(), err
}

func TestStagedVaultCheckReadsUnderInheritedLocks(t *testing.T) {
	c := newStagedCheck(t)

	if out, err := runStaged(t, c, nil); err != nil || strings.TrimSpace(out) != stagedReport {
		t.Fatalf("empty vault: %q %v", out, err)
	}

	writeImport(t, c.vault)
	single, _ := stageViaAdmin(t, c.vault)
	if out, err := runStaged(t, c, nil); err != nil || strings.TrimSpace(out) != stagedReport {
		t.Fatalf("version 1: %q %v", out, err)
	}

	entry, exit := stageRoutes(t, c.vault)
	if out, err := runStaged(t, c, nil); err != nil || strings.TrimSpace(out) != stagedReport {
		t.Fatalf("version 2: %q %v", out, err)
	}

	vault, err := c.vault.open()
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if info, err := vault.readStage(vaultTestProfile); err != nil || info != single {
		t.Fatalf("legacy stage: %+v %v", info, err)
	}
	if info, err := vault.readRouteStage(vaultTestProfile, helperauth.StageRoleExit); err != nil || info != exit {
		t.Fatalf("exit stage: %+v %v", info, err)
	}
	if info, err := vault.readRouteStage(vaultTestProfile, helperauth.StageRoleEntry); err != nil || info != entry {
		t.Fatalf("entry stage: %+v %v", info, err)
	}
}

func TestStagedVaultCheckRefusals(t *testing.T) {
	otherFile := func(t *testing.T, c stagedVaultCheck) *os.File {
		path := filepath.Join(c.maintenanceDir(), "other.lock")
		writeMode(t, path, "", 0o600)
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		return file
	}

	for name, tt := range map[string]struct {
		setup func(*testing.T, stagedVaultCheck)
		args  func(*testing.T, stagedVaultCheck) func(m, v *os.File) []string
		want  string
	}{
		"installed helper": {setup: func(t *testing.T, c stagedVaultCheck) {
			installed := filepath.Join(c.root, "egresslab-helper")
			writeMode(t, installed, "installed", 0o755)
			os.Remove(c.executable)
			if err := os.Symlink(installed, c.executable); err != nil {
				t.Fatal(err)
			}
		}, want: "expected a staged candidate"},
		"writable stage": {setup: func(t *testing.T, c stagedVaultCheck) {
			chmod(t, c.candidateDir(), 0o770)
		}, want: "writable by group"},
		"same descriptor": {args: func(t *testing.T, c stagedVaultCheck) func(m, v *os.File) []string {
			return func(m, v *os.File) []string { fd := inherit(t, v); return []string{fd, fd} }
		}, want: "must differ"},
		"standard descriptor": {args: func(t *testing.T, c stagedVaultCheck) func(m, v *os.File) []string {
			return func(m, v *os.File) []string { return []string{"2", inherit(t, v)} }
		}, want: "usage"},
		"no descriptor": {args: func(t *testing.T, c stagedVaultCheck) func(m, v *os.File) []string {
			return func(m, v *os.File) []string { return []string{inherit(t, m)} }
		}, want: "usage"},
		"closed descriptor": {args: func(t *testing.T, c stagedVaultCheck) func(m, v *os.File) []string {
			return func(m, v *os.File) []string { return []string{"399", inherit(t, v)} }
		}, want: "invalid maintenance.lock descriptor"},
		"another file": {args: func(t *testing.T, c stagedVaultCheck) func(m, v *os.File) []string {
			return func(m, v *os.File) []string { return []string{inherit(t, otherFile(t, c)), inherit(t, v)} }
		}, want: "lock identity mismatch"},
		"lock held by another": {args: func(t *testing.T, c stagedVaultCheck) func(m, v *os.File) []string {
			return func(m, v *os.File) []string {
				fresh, err := os.OpenFile(c.maintenanceLock(), os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer fresh.Close()
				return []string{inherit(t, fresh), inherit(t, v)}
			}
		}, want: "exclusive lock unavailable"},
		"unsafe lock file": {setup: func(t *testing.T, c stagedVaultCheck) {
			chmod(t, c.maintenanceLock(), 0o640)
		}, want: "unsafe installation file"},
		"pending import": {setup: func(t *testing.T, c stagedVaultCheck) { writeImport(t, c.vault) }, want: "pending"},
		"missing key": {setup: func(t *testing.T, c stagedVaultCheck) {
			if err := os.Remove(c.vault.keyPath()); err != nil {
				t.Fatal(err)
			}
		}, want: "vault key missing"},
		"wrong key": {setup: func(t *testing.T, c stagedVaultCheck) {
			writeMode(t, c.vault.keyPath(), strings.Repeat("k", 32), 0o600)
		}, want: "cannot read the existing vault"},
		"corrupt data": {setup: func(t *testing.T, c stagedVaultCheck) {
			writeMode(t, c.vault.dataPath(), "{not json", 0o600)
		}, want: "cannot read the existing vault"},
		"tampered ciphertext": {setup: func(t *testing.T, c stagedVaultCheck) {
			tamperCiphertext(t, c.vault)
		}, want: "cannot read the existing vault"},
		"unknown version": {setup: func(t *testing.T, c stagedVaultCheck) {
			data, err := os.ReadFile(c.vault.dataPath())
			if err != nil {
				t.Fatal(err)
			}
			writeMode(t, c.vault.dataPath(), strings.Replace(string(data), `"version": 1,`, `"version": 99,`, 1), 0o600)
		}, want: "unsupported version 99"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newStagedCheck(t)
			writeImport(t, c.vault)
			stageViaAdmin(t, c.vault)
			if tt.setup != nil {
				tt.setup(t, c)
			}
			var args func(m, v *os.File) []string
			if tt.args != nil {
				args = tt.args(t, c)
			}

			if out, err := runStaged(t, c, args); err == nil || out != "" || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %q %v, want %q", out, err, tt.want)
			}
		})
	}
}

// An unlocked or shared descriptor must be refused, and the check must not take the exclusive lock.
func TestStagedVaultCheckRefusesALockNotHeldExclusively(t *testing.T) {
	for name, how := range map[string]int{"unlocked": 0, "shared": syscall.LOCK_SH} {
		t.Run(name, func(t *testing.T) {
			c := newStagedCheck(t)
			vault := holdLock(t, c.vault.lockPath())
			maintenance, err := os.OpenFile(c.maintenanceLock(), os.O_RDWR|syscall.O_NONBLOCK, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer maintenance.Close()
			if how != 0 {
				if err := syscall.Flock(int(maintenance.Fd()), how|syscall.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			}

			var out bytes.Buffer
			err = c.run([]string{inherit(t, maintenance), inherit(t, vault)}, &out)
			if err == nil || out.Len() != 0 || !strings.Contains(err.Error(), "exclusive lock not held") {
				t.Fatalf("got %q %v", out.String(), err)
			}
			other, err := os.Open(c.maintenanceLock())
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if err := syscall.Flock(int(other.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
				t.Fatal("the check took the exclusive lock")
			}
		})
	}
}

// The check in its own process, with the locks inherited as the installer passes them: its exit
// must leave them with the parent.
func TestStagedVaultCheckChildKeepsTheLocks(t *testing.T) {
	c := newStagedCheck(t)
	maintenance, vault := holdLock(t, c.maintenanceLock()), holdLock(t, c.vault.lockPath())

	child := exec.Command(os.Args[0], "-test.run=^TestStagedVaultCheckChildProcess$")
	child.Env = append(os.Environ(), "EGRESSLAB_STAGED_CHECK_ROOT="+c.root)
	child.ExtraFiles = []*os.File{maintenance, vault}
	out, err := child.CombinedOutput()
	if err != nil || !strings.Contains(string(out), stagedReport) {
		t.Fatalf("child: %v\n%s", err, out)
	}

	requireLockHeld(t, maintenance, c.maintenanceLock())
	requireLockHeld(t, vault, c.vault.lockPath())
}

func TestStagedVaultCheckChildProcess(t *testing.T) {
	root := os.Getenv("EGRESSLAB_STAGED_CHECK_ROOT")
	if root == "" {
		t.Skip("run by TestStagedVaultCheckChildKeepsTheLocks")
	}

	if err := stagedCheckAt(root).run([]string{"3", "4"}, os.Stdout); err != nil {
		t.Fatal(err)
	}
	links, _ := filepath.Glob("/proc/self/fd/*")
	for _, link := range links {
		if target, _ := os.Readlink(link); strings.HasPrefix(target, "socket:") {
			t.Fatalf("the check left a socket open: %s", target)
		}
	}
}
