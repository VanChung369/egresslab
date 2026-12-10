//go:build (unix && !darwin) || windows

package keystore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func openTestKeys(t *testing.T, dir string) KeyStore {
	t.Helper()

	keys, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	return keys
}

func leftovers(t *testing.T, dir string) []string {
	t.Helper()

	found, err := filepath.Glob(filepath.Join(dir, "."+keyFileName+".tmp-*"))
	if err != nil {
		t.Fatal(err)
	}

	return found
}

// Concurrent first runs make one key; the others see it and leave no temporary file.
func TestConcurrentInitializeMakesOneKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	results := make([]error, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = openTestKeys(t, dir).Initialize() })
	}
	wg.Wait()

	made := 0
	for _, err := range results {
		switch {
		case err == nil:
			made++
		case !errors.Is(err, ErrKeyExists):
			t.Fatal(err)
		}
	}

	if made != 1 || len(leftovers(t, dir)) != 0 {
		t.Fatalf("made %d keys, leftovers %v", made, leftovers(t, dir))
	}
}

// A crash before the link leaves a partial temporary file, which blocks nothing; one after it leaves a
// second name for the key, which is kept.
func TestInterruptedCreation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write("."+keyFileName+".tmp-0000000000000000", []byte("ab"))

	keys := openTestKeys(t, dir)
	if err := keys.Initialize(); err != nil {
		t.Fatal(err)
	}

	public, err := keys.PublicKey()
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, keyFileName)
	if err := os.Link(path, filepath.Join(dir, "."+keyFileName+".tmp-1111111111111111")); err != nil {
		t.Fatal(err)
	}

	if err := keys.Initialize(); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("init beside a leftover link: %v", err)
	}

	if again, err := keys.PublicKey(); err != nil || !bytes.Equal(again, public) {
		t.Fatalf("key after a leftover link: %v", err)
	}
}

// A damaged key file, such as an older build's interrupted write, is refused and never replaced.
func TestDamagedKeyIsNeverReplaced(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, keyFileName)
	if err := os.WriteFile(path, []byte("ab"), 0o600); err != nil {
		t.Fatal(err)
	}

	keys := openTestKeys(t, dir)
	if _, err := keys.PublicKey(); err == nil || errors.Is(err, ErrNoKey) {
		t.Fatalf("damaged key: %v", err)
	}

	if err := keys.Initialize(); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("damaged key replaced: %v", err)
	}

	if data, err := os.ReadFile(path); err != nil || string(data) != "ab" {
		t.Fatalf("damaged key changed: %q %v", data, err)
	}
}
