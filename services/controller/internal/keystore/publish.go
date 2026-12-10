//go:build (unix && !darwin) || windows

package keystore

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// publishKeyFile writes data to a private temporary file, syncs it, then hard-links it to path: after
// a crash the key file is complete or absent, and an existing one is never replaced. A filesystem
// without hard links fails here rather than overwrite.
func publishKeyFile(path string, data []byte) error {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}

	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp-"+hex.EncodeToString(suffix[:]))

	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|openNoFollow, 0o600)
	if err != nil {
		return err
	}

	// Only the temporary name is removed, never the published one.
	defer os.Remove(tmp)

	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}

	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}

	if err := os.Link(tmp, path); errors.Is(err, os.ErrExist) {
		return ErrKeyExists
	} else if err != nil {
		return err
	}

	_ = os.Remove(tmp)

	return syncKeyDir(filepath.Dir(path))
}

// confirmKey reads the published key back. One that does not load is reported, not replaced.
func confirmKey(store seedStore, seed []byte) error {
	stored, err := store.load()
	if err != nil {
		return fmt.Errorf("the new signing key does not load: %w", err)
	}
	defer clear(stored)

	if !bytes.Equal(stored, seed) {
		return errors.New("the new signing key reads back different")
	}

	return nil
}
