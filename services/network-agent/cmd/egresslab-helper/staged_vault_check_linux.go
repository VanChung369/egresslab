//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
)

var transactionStagePattern = regexp.MustCompile(`^txn-[a-z0-9_]{8}$`)

// stagedVaultCheck lets the installer's candidate helper prove it reads the vault before any
// binary is replaced. It runs under the installer's own locks, inherited as descriptors: taking
// them itself would conflict with the installer that holds them.
type stagedVaultCheck struct {
	root       string
	owner      uint32
	executable string // /proc/self/exe outside tests
	vault      vaultLayout
}

var managedStagedCheck = stagedVaultCheck{root: "/", owner: 0, executable: "/proc/self/exe", vault: managedLayout}

func (c stagedVaultCheck) maintenanceDir() string {
	return filepath.Join(c.root, "var", "lib", "egresslab", "maintenance")
}

// The command answers only from a candidate the installer staged, never from an installed helper,
// whose startup and vault commands keep the installation guard.
func (c stagedVaultCheck) validateExecutable() error {
	executable, err := os.Readlink(c.executable)
	if err != nil {
		return err
	}

	candidate := filepath.Dir(executable)
	transaction := filepath.Dir(candidate)
	if filepath.Base(executable) != "egresslab-helper" || filepath.Base(candidate) != "candidate" ||
		!transactionStagePattern.MatchString(filepath.Base(transaction)) ||
		filepath.Dir(transaction) != filepath.Join(c.maintenanceDir(), "staging") {
		return errors.New("expected a staged candidate helper")
	}

	return checkDirChain(candidate, c.root, c.owner)
}

func lockDescriptors(args []string) ([2]int, error) {
	var fds [2]int
	usage := errors.New("usage: egresslab-helper staged-vault-check MAINTENANCE_FD VAULT_FD")
	if len(args) != 2 {
		return fds, usage
	}
	for i, arg := range args {
		fd, err := strconv.Atoi(arg)
		if err != nil || fd < 3 {
			return fds, usage
		}
		fds[i] = fd
	}
	if fds[0] == fds[1] {
		return fds, errors.New("the two lock descriptors must differ")
	}

	return fds, nil
}

// inheritedLock checks that fd is a regular file before wrapping it: closing an arbitrary
// descriptor could close one the Go runtime uses.
func inheritedLock(fd int, name string) (*os.File, error) {
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil || stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return nil, fmt.Errorf("invalid %s descriptor", name)
	}

	return os.NewFile(uintptr(fd), name), nil
}

// requireLocked fails unless an exclusive lock is held on path: a fresh open cannot even share it.
// Without it, an unlocked or shared inherited descriptor would take the exclusive lock below rather
// than prove the installer holds it.
func requireLocked(path string) error {
	probe, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	err = syscall.Flock(int(probe.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	probe.Close()
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return fmt.Errorf("%s: exclusive lock not held by the installer", filepath.Base(path))
	}

	return nil
}

// validateInheritedLock requires the descriptor to be the lock file at path and to hold its
// exclusive lock. It never unlocks: the descriptor shares the installer's open file description,
// so LOCK_UN would release the installer's lock. Closing it does not.
func (c stagedVaultCheck) validateInheritedLock(file *os.File, path string) error {
	if err := checkDirChain(filepath.Dir(path), c.root, c.owner); err != nil {
		return err
	}
	if err := validateInstallationFile(file, c.owner, 0o600, 0); err != nil {
		return err
	}

	opened, err := file.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() || !os.SameFile(opened, current) {
		return fmt.Errorf("%s: lock identity mismatch", filepath.Base(path))
	}

	if err := requireLocked(path); err != nil {
		return err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("%s: exclusive lock unavailable", filepath.Base(path))
	}

	return nil
}

func (c stagedVaultCheck) run(args []string, stdout io.Writer) error {
	fds, err := lockDescriptors(args)
	if err != nil {
		return err
	}
	if err := c.validateExecutable(); err != nil {
		return err
	}

	paths := [2]string{filepath.Join(c.maintenanceDir(), "maintenance.lock"), c.vault.lockPath()}
	for i, path := range paths {
		file, err := inheritedLock(fds[i], filepath.Base(path))
		if err != nil {
			return err
		}
		defer file.Close()

		if err := c.validateInheritedLock(file, path); err != nil {
			return err
		}
	}

	pending, err := c.vault.fileExists(c.vault.importPath())
	if err != nil || pending {
		return errors.New("pending or unsafe vault import")
	}

	vault, err := c.vault.openContents()
	if err != nil {
		return fmt.Errorf("candidate cannot read the existing vault: %w", err)
	}
	vault.Close()

	return json.NewEncoder(stdout).Encode(vaultCheckReport{Compatible: true, VaultOpened: true})
}
