//go:build unix

package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func systemTool(t *testing.T, mode os.FileMode) (string, string) {
	t.Helper()

	previous := systemBinaryOwner
	systemBinaryOwner = uint32(os.Getuid())
	t.Cleanup(func() { systemBinaryOwner = previous })

	dir := filepath.Join(t.TempDir(), "sbin")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "tool")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}

	return dir, path
}

func TestFindExecutableTakesATrustedTool(t *testing.T) {
	dir, path := systemTool(t, 0o755)

	links := t.TempDir()
	if err := os.Symlink(path, filepath.Join(links, "tool")); err != nil {
		t.Fatal(err)
	}

	for _, dirs := range [][]string{{dir}, {t.TempDir(), links}} {
		if got, err := findExecutable("tool", dirs); err != nil || got != filepath.Join(dirs[len(dirs)-1], "tool") {
			t.Fatalf("%v: %q %v", dirs, got, err)
		}
	}

	if _, err := findExecutable("tool", []string{t.TempDir()}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing tool: %v", err)
	}
}

func TestFindExecutableRefusesAnUnsafeTool(t *testing.T) {
	cases := map[string]func(t *testing.T) string{
		"group-writable": func(t *testing.T) string { dir, _ := systemTool(t, 0o775); return dir },
		"linked through a writable directory": func(t *testing.T) string {
			_, path := systemTool(t, 0o755)
			open := filepath.Join(t.TempDir(), "open")
			if err := os.Mkdir(open, 0o777); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(open, 0o777); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path, filepath.Join(open, "tool")); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.Symlink(filepath.Join(open, "tool"), filepath.Join(dir, "tool")); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"world-writable directory": func(t *testing.T) string {
			dir, _ := systemTool(t, 0o755)
			if err := os.Chmod(dir, 0o777); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"another owner": func(t *testing.T) string {
			if os.Getuid() != 0 {
				t.Skip("needs root to change the owner")
			}
			dir, path := systemTool(t, 0o755)
			if err := os.Chown(path, 12345, 12345); err != nil {
				t.Fatal(err)
			}
			return dir
		},
	}

	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			// A refused tool is not passed over for a trusted one further on.
			trusted, _ := systemTool(t, 0o755)
			if got, err := findExecutable("tool", []string{dir, trusted}); err == nil {
				t.Fatalf("unsafe tool taken: %q", got)
			}
		})
	}
}

func TestSystemCommandsGetAFixedEnvironment(t *testing.T) {
	t.Setenv("LD_PRELOAD", "/nonexistent/preload.so")
	if env := systemCommand(t.Context(), "/bin/true").Environ(); !slices.Equal(env, systemEnv) {
		t.Fatalf("environment %v", env)
	}
}

// bin/tool -> ../alias/../tool and alias -> real/sub: the kernel opens real/tool, while cleaning the path
// first would name tool. The check must follow the kernel either way.
func TestFindExecutableFollowsDotDotAfterALink(t *testing.T) {
	previous := systemBinaryOwner
	systemBinaryOwner = uint32(os.Getuid())
	t.Cleanup(func() { systemBinaryOwner = previous })

	// Each time, one of real/tool and tool is group-writable.
	for realMode, decoyMode := range map[os.FileMode]os.FileMode{0o755: 0o775, 0o775: 0o755} {
		base := t.TempDir()
		for _, dir := range []string{"bin", "real/sub"} {
			if err := os.MkdirAll(filepath.Join(base, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}

		for name, mode := range map[string]os.FileMode{"real/tool": realMode, "tool": decoyMode} {
			path := filepath.Join(base, name)
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}

		if err := os.Symlink("real/sub", filepath.Join(base, "alias")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../alias/../tool", filepath.Join(base, "bin", "tool")); err != nil {
			t.Fatal(err)
		}

		_, err := findExecutable("tool", []string{filepath.Join(base, "bin")})
		if trusted := realMode == 0o755; (err == nil) != trusted {
			t.Fatalf("real/tool mode %o: %v", realMode, err)
		}
	}
}

// The tools the helper runs pass the check where they are installed; one absent is skipped.
func TestSystemToolsHereAreTrusted(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the helper's tools are Linux's")
	}

	for _, name := range []string{"ip", "nft", "wg", "nsenter", "setpriv", "cat", "ss", "sysctl"} {
		if _, err := findSystemBinary(name); err != nil && !strings.HasSuffix(err.Error(), "not found") {
			t.Error(err)
		}
	}
}
