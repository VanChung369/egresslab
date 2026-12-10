//go:build windows

package keystore

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

type fakeDirInfo struct{ attributes uint32 }

func (fakeDirInfo) Name() string       { return "data" }
func (fakeDirInfo) Size() int64        { return 0 }
func (fakeDirInfo) Mode() os.FileMode  { return os.ModeDir | 0o777 }
func (fakeDirInfo) ModTime() time.Time { return time.Time{} }
func (fakeDirInfo) IsDir() bool        { return true }
func (i fakeDirInfo) Sys() any         { return &syscall.Win32FileAttributeData{FileAttributes: i.attributes} }

func TestPlainDirectoryReadsTheReparseAttribute(t *testing.T) {
	if !plainDirectory(fakeDirInfo{syscall.FILE_ATTRIBUTE_DIRECTORY}) ||
		plainDirectory(fakeDirInfo{syscall.FILE_ATTRIBUTE_DIRECTORY | syscall.FILE_ATTRIBUTE_REPARSE_POINT}) {
		t.Fatal("a reparse directory reported as a directory was taken for a plain one")
	}
}

// A key directory reached through a junction is refused, for a new key and for one already there.
func TestDPAPIKeyStoreRefusesAJunction(t *testing.T) {
	real := t.TempDir()
	if err := openTestKeys(t, real).Initialize(); err != nil {
		t.Fatal(err)
	}

	junction := filepath.Join(t.TempDir(), "data")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, real).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, out)
	}

	keys := openTestKeys(t, junction)
	if _, err := keys.PublicKey(); err == nil || errors.Is(err, ErrNoKey) {
		t.Fatalf("key read through a junction: %v", err)
	}

	if err := os.Remove(filepath.Join(real, keyFileName)); err != nil {
		t.Fatal(err)
	}

	if err := keys.Initialize(); err == nil || errors.Is(err, ErrKeyExists) {
		t.Fatalf("key made through a junction: %v", err)
	}
}

func TestDPAPIKeyStore(t *testing.T) {
	dir := t.TempDir()

	keys, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := keys.PublicKey(); !errors.Is(err, ErrNoKey) {
		t.Fatalf("before init: %v", err)
	}

	if err := keys.Initialize(); err != nil {
		t.Fatal(err)
	}

	store := dpapiStore{path: filepath.Join(dir, keyFileName)}

	first, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(first)

	protected, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}

	if len(first) != ed25519.SeedSize || bytes.Contains(protected, first) {
		t.Fatal("plaintext seed found in the protected file")
	}

	public, err := keys.PublicKey()
	if err != nil {
		t.Fatal(err)
	}

	signature, err := keys.Sign([]byte("message"))
	if err != nil || !ed25519.Verify(public, []byte("message"), signature) {
		t.Fatalf("signature: %v", err)
	}

	if err := keys.Initialize(); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("existing key overwritten: %v", err)
	}

	again, err := store.load()
	if err != nil || !bytes.Equal(first, again) {
		t.Fatalf("seed changed after a refused init: %v", err)
	}

	if err := os.WriteFile(store.path, []byte("invalid protected data"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := keys.PublicKey(); err == nil {
		t.Fatal("corrupt protected key accepted")
	}

	if _, err := Open("relative"); err == nil {
		t.Fatal("relative data directory accepted")
	}
}
