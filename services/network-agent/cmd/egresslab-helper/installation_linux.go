package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"syscall"
)

const (
	maintenanceDirectory = "var/lib/egresslab/maintenance"
	installationFile     = "etc/egresslab/installation.json"
	// install-runtime.py writes it before removing any binary and removes it last.
	uninstallMarker = "var/lib/egresslab/uninstall.pending"
)

var (
	installedCommands = []string{
		"egresslab-agent", "egresslab-helper", "egresslab-helperctl",
		"egresslab-probe", "egresslab-proxy-dial", "egresslab-lab-recover",
	}
	releaseVersionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	releaseCommitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	archiveDigestPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type installedRuntime struct {
	Version  string            `json:"version"`
	Commit   string            `json:"commit"`
	Arch     string            `json:"goarch"`
	Binaries map[string]string `json:"binaries"`
}

func withRuntimeInstallation(receiptRequired bool, run func() error) error {
	lock, err := lockRuntimeInstallation("/", "/proc/self/exe", 0, receiptRequired)
	if err != nil {
		return err
	}
	defer lock.Close()
	return run()
}

func lockRuntimeInstallation(root, executable string, owner uint32, receiptRequired bool) (*os.File, error) {
	return lockRuntimeInstallationMode(root, executable, owner, receiptRequired, false)
}

// Every helper holds the maintenance lock shared for its whole run; the installer and socket
// recovery hold it exclusively.
func lockRuntimeInstallationMode(root, executable string, owner uint32, receiptRequired, exclusive bool) (*os.File, error) {
	dir := root
	for _, component := range []string{"var", "lib", "egresslab", "maintenance"} {
		if err := checkDirChain(dir, root, owner); err != nil {
			return nil, fmt.Errorf("runtime maintenance: %w", err)
		}
		dir = filepath.Join(dir, component)
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("runtime maintenance: %w", err)
		}
	}
	if err := checkDirChain(dir, root, owner); err != nil {
		return nil, fmt.Errorf("runtime maintenance: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "maintenance.lock"),
		os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("runtime maintenance: %w", err)
	}
	if err := validateInstallationFile(lock, owner, 0o600, 0); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("runtime maintenance lock: %w", err)
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(lock.Fd()), mode|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("runtime maintenance lock unavailable: %w", err)
	}
	if err := verifyRuntimeInstallation(root, executable, owner, receiptRequired); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("runtime installation: %w", err)
	}
	return lock, nil
}

func verifyRuntimeInstallation(root, executable string, owner uint32, receiptRequired bool) error {
	if _, err := os.Lstat(filepath.Join(root, uninstallMarker)); err == nil {
		return errors.New("runtime uninstall is incomplete; resume uninstall")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(filepath.Join(root, maintenanceDirectory, "transaction.json")); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return errors.New("interrupted installation, finish or roll back the transaction before starting the helper")
	}

	path := filepath.Join(root, installationFile)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if receiptRequired {
			return errors.New("managed activation requires an installation receipt")
		}
		// Manual installations made before the transaction manager have no receipt.
		return nil
	} else if err != nil {
		return err
	}
	if err := checkDirChain(filepath.Dir(path), root, owner); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := validateInstallationFile(file, owner, 0o644, 64*1024); err != nil {
		return err
	}
	var receipt installedRuntime
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&receipt); err != nil {
		return fmt.Errorf("invalid installation receipt: %w", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("installation receipt has trailing data")
	}
	if !releaseVersionPattern.MatchString(receipt.Version) || !releaseCommitPattern.MatchString(receipt.Commit) ||
		receipt.Arch != runtime.GOARCH || len(receipt.Binaries) != len(installedCommands) {
		return errors.New("invalid installation receipt")
	}

	bin := filepath.Join(root, "usr/local/bin")
	if err := checkDirChain(bin, root, owner); err != nil {
		return err
	}
	running, err := os.Stat(executable)
	if err != nil {
		return err
	}
	for _, name := range installedCommands {
		digest := receipt.Binaries[name]
		if !archiveDigestPattern.MatchString(digest) {
			return fmt.Errorf("installation receipt has no valid digest for %s", name)
		}
		if err := verifyInstalledCommand(filepath.Join(bin, name), digest, owner, running); err != nil {
			return err
		}
	}
	return nil
}

func verifyInstalledCommand(path, digest string, owner uint32, running os.FileInfo) error {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := validateInstallationFile(file, owner, 0o755, 128*1024*1024); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if filepath.Base(path) == "egresslab-helper" {
		current, err := file.Stat()
		if err != nil {
			return err
		}
		if !os.SameFile(current, running) {
			return errors.New("running helper is not the installed executable")
		}
	}
	checksum := sha256.New()
	if _, err := io.Copy(checksum, file); err != nil {
		return err
	}
	if hex.EncodeToString(checksum.Sum(nil)) != digest {
		return fmt.Errorf("installed digest mismatch: %s", filepath.Base(path))
	}
	return nil
}

func validateInstallationFile(file *os.File, owner uint32, mode os.FileMode, limit int64) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 || stat.Uid != owner ||
		info.Mode() != mode || info.Size() > limit {
		return errors.New("unsafe installation file ownership, mode or size")
	}
	return nil
}
