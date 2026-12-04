package desktop

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
)

const (
	servedEndpointsFile = "served-endpoints.json"

	// CodeListenerLost: the endpoint was served by a controller that ended without stopping it. Its
	// listener is gone with that process; nothing restarts it.
	CodeListenerLost = "LISTENER_LOST"
)

type servedRecordFile struct {
	Version   int      `json:"version"`
	Endpoints []string `json:"endpoints"`
}

// servedRecord names, durably, the endpoints this controller serves: the next controller reads what
// one that was killed, crashed or restarted by the app left there, and reports those endpoints lost.
type servedRecord struct {
	path string
	mu   sync.Mutex
}

func newServedRecord(dataDir string) *servedRecord {
	return &servedRecord{path: filepath.Join(dataDir, servedEndpointsFile)}
}

func (r *servedRecord) read() ([]string, error) {
	var file servedRecordFile

	found, err := readJSONFile(r.path, &file)
	if err != nil || !found {
		return nil, err
	}

	if file.Version != 1 {
		return nil, fmt.Errorf("read %s: unsupported version %d", servedEndpointsFile, file.Version)
	}

	return file.Endpoints, nil
}

func (r *servedRecord) update(change func([]string) []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	ids, err := r.read()
	if err != nil {
		return err
	}

	return writeJSONFile(r.path, servedRecordFile{Version: 1, Endpoints: change(ids)})
}

func (r *servedRecord) add(endpointID string) error {
	return r.update(func(ids []string) []string {
		if slices.Contains(ids, endpointID) {
			return ids
		}

		return append(ids, endpointID)
	})
}

func (r *servedRecord) remove(endpointID string) error {
	return r.update(func(ids []string) []string {
		return slices.DeleteFunc(ids, func(id string) bool { return id == endpointID })
	})
}

// takeLost returns what a previous controller left served, and clears it. An unreadable record is
// cleared too, so that it refuses no later start; what it named is then reported in the log only. A
// record that cannot be cleared is still reported, and read again by the next controller.
func (r *servedRecord) takeLost() ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	ids, readErr := r.read()
	if readErr == nil && len(ids) == 0 {
		return nil, nil
	}

	if err := writeJSONFile(r.path, servedRecordFile{Version: 1, Endpoints: []string{}}); err != nil {
		return ids, errors.Join(readErr, err)
	}

	return ids, readErr
}
