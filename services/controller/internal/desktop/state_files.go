package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

// replaceFile is a variable so that tests can fail a write.
var replaceFile = control.ReplaceStateFile

// readJSONFile decodes exactly one value with no unknown field; a missing file is (false, nil).
func readJSONFile(path string, value any) (bool, error) {
	data, err := control.ReadStateFile(path)

	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(value); err != nil {
		return false, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}

	if err := decoder.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read %s: trailing data", filepath.Base(path))
	}

	if err := control.RejectRepeatedKeys(data); err != nil {
		return false, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}

	return true, nil
}

// writeJSONFile writes a private temporary file, then syncs the folder so the replace survives a crash.
func writeJSONFile(path string, value any) error {
	contents, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}

	if _, err := tmp.Write(contents); err != nil {
		tmp.Close()
		return err
	}

	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}

	if err := tmp.Close(); err != nil {
		return err
	}

	if err := replaceFile(tmp.Name(), path); err != nil {
		return err
	}

	return control.SyncStateDir(dir)
}
