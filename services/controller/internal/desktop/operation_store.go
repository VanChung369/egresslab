package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

const (
	operationsFile = "desktop-operations.json"

	// keptOperations bounds the written history, and as many endpoint operations again in memory;
	// with them the list reply stays under the IPC frame limit.
	keptOperations = 100
)

// replaceFile is a variable so that tests can fail a write.
var replaceFile = control.ReplaceStateFile

// storedOperation keeps a trust intent's provider and target store-side; the API shows Operation only.
type storedOperation struct {
	Operation

	Provider string `json:"provider,omitempty"`
	Target   string `json:"target,omitempty"`
}

type operationFile struct {
	Version    int               `json:"version"`
	Operations []storedOperation `json:"operations"`
}

// operationStore is the desktop controller's own file; one controller holds the data directory.
type operationStore struct {
	path string
	ops  []storedOperation // oldest first
}

// openOperationStore reads the history and marks what was queued or running as interrupted.
func openOperationStore(dataDir string, now time.Time) (*operationStore, int, error) {
	s := &operationStore{path: filepath.Join(dataDir, operationsFile)}

	data, err := control.ReadStateFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, 0, nil
	case err != nil:
		return nil, 0, err
	}

	var file operationFile

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&file); err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", operationsFile, err)
	}

	if err := decoder.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		return nil, 0, fmt.Errorf("read %s: trailing data", operationsFile)
	}

	if file.Version != 1 {
		return nil, 0, fmt.Errorf("read %s: unsupported version %d", operationsFile, file.Version)
	}

	for _, op := range file.Operations {
		if !control.ValidDesktopOperationID(op.ID) {
			return nil, 0, fmt.Errorf("read %s: invalid operation", operationsFile)
		}
	}

	s.ops = file.Operations

	interrupted := 0

	for i := range s.ops {
		if s.ops[i].active() {
			s.ops[i].Status = OpInterrupted
			s.ops[i].CompletedAt = &now
			interrupted++
		}
	}

	if interrupted > 0 {
		if err := s.write(s.ops); err != nil {
			return nil, 0, err
		}
	}

	return s, interrupted, nil
}

// put records op durably, replacing the record with its ID; memory changes only once the file did.
// An endpoint's operations stay in memory: what they change ends with this process, and a controller
// from before them could not read the history with their endpoint ID in it.
func (s *operationStore) put(op storedOperation) error {
	next := s.with(op)
	if op.EndpointID == "" {
		if err := s.write(next); err != nil {
			return err
		}
	}

	s.ops = next

	return nil
}

// keep records op in memory only, after a failed write.
func (s *operationStore) keep(op storedOperation) { s.ops = s.with(op) }

func (s *operationStore) with(op storedOperation) []storedOperation {
	next := slices.Clone(s.ops)

	if i := slices.IndexFunc(next, func(o storedOperation) bool { return o.ID == op.ID }); i >= 0 {
		next[i] = op
	} else {
		next = append(next, op)
	}

	// Each kind is trimmed on its own count, so endpoint operations never push a written one out.
	for _, endpoint := range []bool{false, true} {
		extra := -keptOperations
		for _, o := range next {
			if (o.EndpointID != "") == endpoint {
				extra++
			}
		}

		next = slices.DeleteFunc(next, func(o storedOperation) bool {
			if extra > 0 && (o.EndpointID != "") == endpoint {
				extra--
				return true
			}

			return false
		})
	}

	return next
}

func (s *operationStore) list() []Operation {
	out := make([]Operation, 0, len(s.ops))
	for i := len(s.ops) - 1; i >= 0; i-- {
		out = append(out, s.ops[i].Operation)
	}

	return out
}

func (s *operationStore) get(id string) (Operation, bool) {
	for _, op := range s.ops {
		if op.ID == id {
			return op.Operation, true
		}
	}

	return Operation{}, false
}

func (s *operationStore) write(ops []storedOperation) error {
	durable := slices.DeleteFunc(slices.Clone(ops), func(op storedOperation) bool { return op.EndpointID != "" })

	contents, err := json.MarshalIndent(operationFile{Version: 1, Operations: durable}, "", "  ")
	if err != nil {
		return err
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".desktop-operations-*.tmp")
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

	return replaceFile(tmp.Name(), s.path)
}
