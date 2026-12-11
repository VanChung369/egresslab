//go:build linux

package transport

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	testTrustMode = 0o644
	emptyDigest   = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

func writeTrust(t *testing.T, f executableFixture, name string, data []byte) (string, string) {
	t.Helper()
	path := filepath.Join(f.dir, name)
	if err := os.WriteFile(path, data, testTrustMode); err != nil {
		t.Fatal(err)
	}
	chmod(t, path, testTrustMode)
	return path, fileDigest(t, path)
}

func TestVerifyTrust(t *testing.T) {
	f := newExecutableFixture(t)
	path, digest := writeTrust(t, f, "ca.pem", []byte("-----BEGIN CERTIFICATE-----\n"))

	identity, err := f.policy.verifyTrust(path, digest)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	if identity != (FileIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}) {
		t.Fatalf("identity %+v", identity)
	}
}

func TestVerifyTrustRefusals(t *testing.T) {
	for name, tc := range map[string]func(t *testing.T, f *executableFixture) (string, string){
		"changed after pinning": func(t *testing.T, f *executableFixture) (string, string) {
			path, digest := writeTrust(t, *f, "ca.pem", []byte("ca one"))
			writeTrust(t, *f, "ca.pem", []byte("ca one\nca two"))
			return path, digest
		},
		"malformed digest": func(t *testing.T, f *executableFixture) (string, string) {
			path, digest := writeTrust(t, *f, "ca.pem", []byte("ca"))
			return path, strings.ToUpper(digest)
		},
		"relative path": func(t *testing.T, f *executableFixture) (string, string) {
			_, digest := writeTrust(t, *f, "ca.pem", []byte("ca"))
			return "bin/ca.pem", digest
		},
		"symlink": func(t *testing.T, f *executableFixture) (string, string) {
			path, digest := writeTrust(t, *f, "ca.pem", []byte("ca"))
			link := filepath.Join(f.dir, "link.pem")
			if err := os.Symlink(path, link); err != nil {
				t.Fatal(err)
			}
			return link, digest
		},
		"writable by others": func(t *testing.T, f *executableFixture) (string, string) {
			path, digest := writeTrust(t, *f, "ca.pem", []byte("ca"))
			chmod(t, path, 0o646)
			return path, digest
		},
		"writable parent": func(t *testing.T, f *executableFixture) (string, string) {
			path, digest := writeTrust(t, *f, "ca.pem", []byte("ca"))
			chmod(t, f.dir, 0o775)
			return path, digest
		},
		"other owner": func(t *testing.T, f *executableFixture) (string, string) {
			f.policy.owner++
			return writeTrust(t, *f, "ca.pem", []byte("ca"))
		},
		"oversized": func(t *testing.T, f *executableFixture) (string, string) {
			return writeTrust(t, *f, "ca.pem", make([]byte, maxTrustBytes+1))
		},
		"setuid": func(t *testing.T, f *executableFixture) (string, string) {
			path, digest := writeTrust(t, *f, "ca.pem", []byte("ca"))
			chmod(t, path, os.ModeSetuid|testTrustMode)
			return path, digest
		},
		"directory": func(t *testing.T, f *executableFixture) (string, string) {
			_, digest := writeTrust(t, *f, "ca.pem", []byte("ca"))
			return f.dir, digest
		},
		"fifo": func(t *testing.T, f *executableFixture) (string, string) {
			path := filepath.Join(f.dir, "fifo.pem")
			if err := syscall.Mkfifo(path, testTrustMode); err != nil {
				t.Fatal(err)
			}
			return path, emptyDigest
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newExecutableFixture(t)
			path, digest := tc(t, &f)
			if identity, err := f.policy.verifyTrust(path, digest); !errors.Is(err, ErrTrustRefused) ||
				identity != (FileIdentity{}) {
				t.Errorf("accepted %+v (%v)", identity, err)
			}
		})
	}
}
