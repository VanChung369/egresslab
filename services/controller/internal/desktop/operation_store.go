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

// storedOperation keeps a trust intent's provider and target store-side, and a connection check's
// address in memory; the API shows Operation only.
type storedOperation struct {
	Operation

	Provider string `json:"provider,omitempty"`
	Target   string `json:"target,omitempty"`
	CheckURL string `json:"-"`
}

type operationFile struct {
	Version       int               `json:"version"`
	Operations    []storedOperation `json:"operations"`
	TunnelImports *[]TunnelImport   `json:"tunnel_imports,omitempty"`
}

// TunnelImport records a successful desktop import. Only the helper can confirm its vault contents.
type TunnelImport struct {
	ProfileID string `json:"profile_id"`
	RuntimeID string `json:"runtime_id"`
	StageRole string `json:"stage_role,omitempty"`
}

// operationStore is the desktop controller's own file; one controller holds the data directory.
type operationStore struct {
	path    string
	ops     []storedOperation // oldest first
	imports []TunnelImport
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

	if err := control.RejectRepeatedKeys(data); err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", operationsFile, err)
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
	if file.TunnelImports != nil {
		s.imports = *file.TunnelImports
	} else {
		// A journal created before the inventory existed can seed it from the imports still present.
		for _, op := range s.ops {
			s.imports = importsAfter(s.imports, op.Operation)
		}
	}

	interrupted := 0

	for i := range s.ops {
		if s.ops[i].active() {
			s.ops[i].Status = OpInterrupted
			s.ops[i].CompletedAt = &now
			interrupted++
		}
	}

	if interrupted > 0 {
		if err := s.write(s.ops, s.imports); err != nil {
			return nil, 0, err
		}
	}

	return s, interrupted, nil
}

// put changes memory only once the file did; listenerOnly operations stay in memory.
func (s *operationStore) put(op storedOperation) error {
	next := s.with(op)
	if !op.listenerOnly() {
		imports := importsAfter(s.imports, op.Operation)
		if err := s.write(next, imports); err != nil {
			return err
		}
		s.imports = imports
	}

	s.ops = next

	return nil
}

func importsAfter(imports []TunnelImport, op Operation) []TunnelImport {
	if op.Status != OpSucceeded {
		return imports
	}
	switch op.Kind {
	case OpImportConfig:
		if op.StageID == "" || !control.ValidProfileID(op.ProfileID) || !control.ValidRuntimeID(op.RuntimeID) ||
			(op.StageRole != "" && !control.ValidRouteStageRole(op.StageRole)) {
			return imports
		}
		entry := TunnelImport{ProfileID: op.ProfileID, RuntimeID: op.RuntimeID, StageRole: op.StageRole}
		next := slices.DeleteFunc(slices.Clone(imports), func(record TunnelImport) bool { return record == entry })
		return append(next, entry)
	case OpDeleteProfile:
		return slices.DeleteFunc(slices.Clone(imports), func(record TunnelImport) bool { return record.ProfileID == op.ProfileID })
	case OpUntrust:
		return slices.DeleteFunc(slices.Clone(imports), func(record TunnelImport) bool { return record.RuntimeID == op.RuntimeID })
	default:
		return imports
	}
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

	// Each kind is trimmed on its own count, so listener operations never push a written one out.
	for _, listenerOnly := range []bool{false, true} {
		extra := -keptOperations
		for _, o := range next {
			if o.listenerOnly() == listenerOnly {
				extra++
			}
		}

		next = slices.DeleteFunc(next, func(o storedOperation) bool {
			if extra > 0 && o.listenerOnly() == listenerOnly {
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

func (s *operationStore) write(ops []storedOperation, imports []TunnelImport) error {
	durable := slices.DeleteFunc(slices.Clone(ops), func(op storedOperation) bool { return op.listenerOnly() })
	// The attempt budget belongs to the running supervisor. Keep the on-disk operation format
	// readable by controllers that only know the durable checkpoints.
	for i := range durable {
		durable[i].Attempt, durable[i].AttemptLimit = 0, 0
	}

	if imports == nil {
		imports = []TunnelImport{}
	}
	return writeJSONFile(s.path, operationFile{Version: 1, Operations: durable, TunnelImports: &imports})
}
