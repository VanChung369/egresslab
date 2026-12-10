//go:build unix

package labruntime

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func fakeLimactl(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()

	path := filepath.Join(dir, "limactl")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}

	return path
}

func useLimactlCandidates(t *testing.T, candidates ...string) {
	previous := limactlCandidates
	limactlCandidates = candidates
	t.Cleanup(func() { limactlCandidates = previous })
}

func TestResolveLimactl(t *testing.T) {
	dir := t.TempDir()
	trusted := fakeLimactl(t, dir, 0o755)
	want, err := filepath.EvalSymlinks(trusted)
	if err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(t.TempDir(), "limactl")
	if err := os.Symlink(trusted, link); err != nil {
		t.Fatal(err)
	}

	useLimactlCandidates(t, filepath.Join(dir, "missing"), link)
	if got, err := resolveLimactl(); err != nil || got != want {
		t.Fatalf("resolved %q, %v", got, err)
	}

	// PATH is not searched: a limactl there is never used, by the launcher either.
	t.Setenv("PATH", dir)
	useLimactlCandidates(t, filepath.Join(t.TempDir(), "limactl"))
	if _, err := resolveLimactl(); !errors.Is(err, errLimaMissing) {
		t.Fatalf("PATH searched: %v", err)
	}

	lima := limaLauncher{instance: defaultLimaInstance}
	_, commandErr := lima.command(t.Context(), "ping")
	_, listErr := listLima(t.Context())
	for _, err := range []error{lima.detect(), commandErr, listErr} {
		if !errors.Is(err, errLimaMissing) {
			t.Fatalf("launcher searched PATH: %v", err)
		}
	}
}

func TestResolveLimactlRefusesUnsafeFiles(t *testing.T) {
	open := func(t *testing.T, mode os.FileMode) string {
		dir := filepath.Join(t.TempDir(), "bin")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return fakeLimactl(t, dir, mode)
	}

	cases := map[string]func(t *testing.T) string{
		"world-writable file": func(t *testing.T) string { return open(t, 0o757) },
		"group-writable file": func(t *testing.T) string { return open(t, 0o775) },
		"not executable":      func(t *testing.T) string { return open(t, 0o644) },
		"world-writable directory": func(t *testing.T) string {
			path := open(t, 0o755)
			if err := os.Chmod(filepath.Dir(path), 0o777); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"another owner": func(t *testing.T) string {
			if os.Getuid() != 0 {
				t.Skip("needs root to change the owner")
			}
			path := open(t, 0o755)
			if err := os.Chown(path, 12345, 12345); err != nil {
				t.Fatal(err)
			}
			return path
		},
	}

	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			useLimactlCandidates(t, setup(t))
			if got, err := resolveLimactl(); !errors.Is(err, errLimaUntrusted) {
				t.Fatalf("resolved %q, %v", got, err)
			}
		})
	}
}
