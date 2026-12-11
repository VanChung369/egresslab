//go:build linux

package transport

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	elfMachineOffset = 18
	elfClassOffset   = 4
	testFileMode     = 0o755
)

type executableFixture struct {
	top    string
	dir    string
	path   string
	digest string
	policy executablePolicy
}

func fileDigest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeExecutable(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(path, data, testFileMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, testFileMode); err != nil {
		t.Fatal(err)
	}
	return fileDigest(t, path)
}

func newExecutableFixture(t *testing.T) executableFixture {
	t.Helper()
	top := t.TempDir()
	if err := os.Chmod(top, testFileMode); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(top, "bin")
	if err := os.Mkdir(dir, testFileMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, testFileMode); err != nil {
		t.Fatal(err)
	}

	self, err := os.ReadFile(selfExecutable(t))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "child")
	digest := writeExecutable(t, path, self)

	return executableFixture{
		top:    top,
		dir:    dir,
		path:   path,
		digest: digest,
		policy: executablePolicy{owner: uint32(os.Getuid()), top: top, maxBytes: maxExecutableBytes},
	}
}

func requireRefused(t *testing.T, name string, executable Executable, err error) {
	t.Helper()
	if !errors.Is(err, ErrExecutableRefused) || executable != (Executable{}) {
		t.Errorf("%s: accepted %+v (%v)", name, executable, err)
	}
}

func TestVerifyPinnedExecutable(t *testing.T) {
	f := newExecutableFixture(t)

	executable, err := f.policy.verifyPinned(f.path, f.digest)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(f.path)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	if executable.path != f.path || executable.identity != (FileIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}) {
		t.Fatalf("got %+v", executable)
	}

	tool, err := f.policy.verifySystemTool(f.path)
	if err != nil || tool != executable {
		t.Fatalf("system tool %+v (%v)", tool, err)
	}
}

func TestVerifyArtifact(t *testing.T) {
	f := newExecutableFixture(t)
	pinned := Artifact{Digest: f.digest, MaxPageSize: 16 << 10}

	if _, err := f.policy.verifyArtifact(f.path, pinned, 16<<10); err != nil {
		t.Fatal(err)
	}
	if executable, err := f.policy.verifyArtifact(f.path, pinned, 64<<10); !errors.Is(err, ErrPageSizeUnsupported) ||
		executable != (Executable{}) {
		t.Fatalf("64 KiB page accepted %+v (%v)", executable, err)
	}
	other := pinned
	other.Digest = strings.Repeat("0", len(f.digest))
	executable, err := f.policy.verifyArtifact(f.path, other, 4<<10)
	requireRefused(t, "another digest", executable, err)
}

func TestVerifyExecutableRefusals(t *testing.T) {
	for name, tc := range map[string]func(t *testing.T, f *executableFixture) (string, string){
		"wrong digest": func(t *testing.T, f *executableFixture) (string, string) {
			return f.path, strings.Repeat("0", len(f.digest))
		},
		"uppercase digest": func(t *testing.T, f *executableFixture) (string, string) {
			return f.path, strings.ToUpper(f.digest)
		},
		"short digest": func(t *testing.T, f *executableFixture) (string, string) {
			return f.path, f.digest[1:]
		},
		"relative path": func(t *testing.T, f *executableFixture) (string, string) {
			return "bin/child", f.digest
		},
		"unclean path": func(t *testing.T, f *executableFixture) (string, string) {
			return filepath.Join(f.dir, "..", "bin") + "/../bin/child", f.digest
		},
		"outside the top": func(t *testing.T, f *executableFixture) (string, string) {
			f.policy.top = f.dir
			return f.top + "/other", f.digest
		},
		"the top itself": func(t *testing.T, f *executableFixture) (string, string) {
			return f.top, f.digest
		},
		"missing": func(t *testing.T, f *executableFixture) (string, string) {
			return filepath.Join(f.dir, "missing"), f.digest
		},
		"directory": func(t *testing.T, f *executableFixture) (string, string) {
			return f.dir, f.digest
		},
		"symlink": func(t *testing.T, f *executableFixture) (string, string) {
			link := filepath.Join(f.dir, "link")
			if err := os.Symlink(f.path, link); err != nil {
				t.Fatal(err)
			}
			return link, f.digest
		},
		"symlinked parent": func(t *testing.T, f *executableFixture) (string, string) {
			link := filepath.Join(f.top, "linked")
			if err := os.Symlink(f.dir, link); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(link, "child"), f.digest
		},
		"group writable": func(t *testing.T, f *executableFixture) (string, string) {
			chmod(t, f.path, 0o775)
			return f.path, f.digest
		},
		"world writable": func(t *testing.T, f *executableFixture) (string, string) {
			chmod(t, f.path, 0o757)
			return f.path, f.digest
		},
		"writable parent": func(t *testing.T, f *executableFixture) (string, string) {
			chmod(t, f.dir, 0o777)
			return f.path, f.digest
		},
		"writable top": func(t *testing.T, f *executableFixture) (string, string) {
			chmod(t, f.top, 0o775)
			return f.path, f.digest
		},
		"setuid": func(t *testing.T, f *executableFixture) (string, string) {
			chmod(t, f.path, os.ModeSetuid|testFileMode)
			return f.path, f.digest
		},
		"setgid": func(t *testing.T, f *executableFixture) (string, string) {
			chmod(t, f.path, os.ModeSetgid|testFileMode)
			return f.path, f.digest
		},
		"not executable": func(t *testing.T, f *executableFixture) (string, string) {
			chmod(t, f.path, 0o644)
			return f.path, f.digest
		},
		"other owner": func(t *testing.T, f *executableFixture) (string, string) {
			f.policy.owner++
			return f.path, f.digest
		},
		"oversized": func(t *testing.T, f *executableFixture) (string, string) {
			f.policy.maxBytes = 1 << 10
			return f.path, f.digest
		},
		"other architecture": func(t *testing.T, f *executableFixture) (string, string) {
			data := readFile(t, f.path)
			binary.LittleEndian.PutUint16(data[elfMachineOffset:], uint16(elf.EM_RISCV))
			path := filepath.Join(f.dir, "riscv")
			return path, writeExecutable(t, path, data)
		},
		"32-bit": func(t *testing.T, f *executableFixture) (string, string) {
			data := readFile(t, f.path)
			data[elfClassOffset] = byte(elf.ELFCLASS32)
			path := filepath.Join(f.dir, "class32")
			return path, writeExecutable(t, path, data)
		},
		"script": func(t *testing.T, f *executableFixture) (string, string) {
			path := filepath.Join(f.dir, "script")
			return path, writeExecutable(t, path, []byte("#!/bin/sh\nexit 0\n"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newExecutableFixture(t)
			path, digest := tc(t, &f)
			executable, err := f.policy.verifyPinned(path, digest)
			requireRefused(t, name, executable, err)
		})
	}
}

func TestSystemPolicyRefusesTemporaryFiles(t *testing.T) {
	f := newExecutableFixture(t)
	executable, err := systemExecutablePolicy.verifyPinned(f.path, f.digest)
	requireRefused(t, "temporary file", executable, err)
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
