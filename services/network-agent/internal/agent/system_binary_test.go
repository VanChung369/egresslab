package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFindExecutableSkipsUnusableCandidates(t *testing.T) {
	// Windows has no Unix execute bits, and only the Linux lab code uses findSystemBinary.
	if runtime.GOOS == "windows" {
		t.Skip("Unix execute permission bits do not exist on Windows")
	}

	// The temporary files belong to the test's user, not root.
	previous := systemBinaryOwner
	systemBinaryOwner = uint32(os.Getuid())
	t.Cleanup(func() { systemBinaryOwner = previous })

	notExecutable := t.TempDir()
	directory := t.TempDir()
	valid := t.TempDir()

	if err := os.WriteFile(filepath.Join(notExecutable, "ip"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(directory, "ip"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(valid, "ip"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := findExecutable("ip", []string{notExecutable, directory, valid})
	if err != nil {
		t.Fatal(err)
	}

	if got != filepath.Join(valid, "ip") {
		t.Fatalf("unexpected executable: %s", got)
	}

	if _, err := findExecutable("ip", []string{notExecutable, directory}); err == nil {
		t.Fatal("unusable candidates were accepted")
	}
}
