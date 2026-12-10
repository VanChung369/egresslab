package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestMaintenanceStartupLock(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	owner := uint32(os.Geteuid())
	helper, err := lockRuntimeInstallation(root, "", owner, false)
	if err != nil {
		t.Fatal(err)
	}
	defer helper.Close()
	file, err := os.Open(filepath.Join(root, maintenanceDirectory, "maintenance.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != syscall.EWOULDBLOCK {
		t.Fatalf("installer could take a live helper's lock: %v", err)
	}
	if err := helper.Close(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if held, err := lockRuntimeInstallation(root, "", owner, false); err == nil {
		_ = held.Close()
		t.Fatal("helper could start during maintenance")
	}
}

// shortTempDir keeps socket paths under the 108-byte limit that long test names exceed.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "egl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeInstalledRuntime(t *testing.T) (root, bin string) {
	t.Helper()
	root = shortTempDir(t)
	bin = filepath.Join(root, "usr/local/bin")
	receiptPath := filepath.Join(root, installationFile)
	for _, dir := range []string{bin, filepath.Dir(receiptPath), filepath.Join(root, maintenanceDirectory)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	receipt := installedRuntime{Version: "v1.2.3", Commit: strings.Repeat("a", 40), Arch: runtime.GOARCH,
		Binaries: map[string]string{}}
	for _, command := range installedCommands {
		contents := []byte(command)
		writeFile(t, filepath.Join(bin, command), contents, 0o755)
		receipt.Binaries[command] = fmt.Sprintf("%x", sha256.Sum256(contents))
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, receiptPath, encoded, 0o644)
	return root, bin
}

func writeFile(t *testing.T, path string, payload []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, payload, mode); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedAndMixedInstallationRefuseHelper(t *testing.T) {
	root, bin := writeInstalledRuntime(t)
	owner := uint32(os.Geteuid())
	write := func(path string, payload []byte, mode os.FileMode) { writeFile(t, path, payload, mode) }
	executable := filepath.Join(bin, "egresslab-helper")
	if err := verifyRuntimeInstallation(root, executable, owner, false); err != nil {
		t.Fatal(err)
	}
	if err := verifyRuntimeInstallation(root, filepath.Join(bin, "egresslab-agent"), owner, false); err == nil {
		t.Fatal("a different running executable passed")
	}
	marker := filepath.Join(root, maintenanceDirectory, "transaction.json")
	write(marker, nil, 0o600)
	if err := verifyRuntimeInstallation(root, executable, owner, false); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("incomplete transaction did not block startup: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(bin, "egresslab-probe"), []byte("old probe"), 0o755)
	if err := verifyRuntimeInstallation(root, executable, owner, false); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("mixed executable set did not block startup: %v", err)
	}
}

// The receipt and some binaries may already be gone; the marker alone blocks startup.
func TestIncompleteUninstallRefusesHelper(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, uninstallMarker)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	owner := uint32(os.Geteuid())
	executable := filepath.Join(root, "usr/local/bin/egresslab-helper")
	if err := verifyRuntimeInstallation(root, executable, owner, false); err != nil {
		t.Fatalf("a manual runtime without a marker was refused: %v", err)
	}
	for _, create := range []func() error{
		func() error { return os.WriteFile(marker, []byte("{}"), 0o644) },
		func() error { return os.Symlink("missing", marker) },
	} {
		if err := create(); err != nil {
			t.Fatal(err)
		}
		for _, required := range []bool{false, true} {
			err := verifyRuntimeInstallation(root, executable, owner, required)
			if err == nil || !strings.Contains(err.Error(), "resume uninstall") {
				t.Fatalf("incomplete uninstall did not block startup: %v", err)
			}
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManagedActivationRequiresReceipt(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	owner := uint32(os.Geteuid())
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(installationFile)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verifyRuntimeInstallation(root, "", owner, false); err != nil {
		t.Fatalf("legacy start without a receipt: %v", err)
	}
	if err := verifyRuntimeInstallation(root, "", owner, true); err == nil ||
		!strings.Contains(err.Error(), "requires an installation receipt") {
		t.Fatalf("managed activation without a receipt: %v", err)
	}
	if held, err := lockRuntimeInstallation(root, "", owner, true); err == nil {
		_ = held.Close()
		t.Fatal("managed activation started without a receipt")
	}
	file, err := os.Open(filepath.Join(root, maintenanceDirectory, "maintenance.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("refused activation kept the maintenance lock: %v", err)
	}
}
