package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Markers live in /run like /run/netns, so both vanish on reboot. A marker records which process created
// a namespace, so a later run can tell one left by a crashed session from one still in use.
const defaultLabMarkerDir = "/run/egresslab/netns"

// Version 2 adds the namespace's identity, written once it is recorded; version 1 is read as legacy.
const (
	labMarkerVersion       = 2
	legacyLabMarkerVersion = 1
)

type labMarker struct {
	Version   int            `json:"version"`
	Name      string         `json:"name"`
	PID       int            `json:"pid"`
	PIDStart  string         `json:"pid_start"`
	CreatedAt time.Time      `json:"created_at"`
	Identity  *netnsIdentity `json:"identity,omitempty"`
}

// sameRecord: the same owner recorded the same namespace.
func (m labMarker) sameRecord(o labMarker) bool {
	return m.PID == o.PID && m.PIDStart == o.PIDStart && m.CreatedAt.Equal(o.CreatedAt) &&
		m.Identity != nil && o.Identity != nil && *m.Identity == *o.Identity
}

type labMarkers struct {
	dir   string
	pid   int
	start string
	now   func() time.Time
}

func newLabMarkers(dir string) (*labMarkers, error) {
	pid := os.Getpid()

	start, err := processStartTime(pid)
	if err != nil {
		return nil, fmt.Errorf("read own process start time: %w", err)
	}

	return &labMarkers{dir: dir, pid: pid, start: start, now: time.Now}, nil
}

func (m *labMarkers) path(name string) string {
	return filepath.Join(m.dir, name+".json")
}

// writeNew writes a marker before its namespace exists, never replacing anything at its path.
func (m *labMarkers) writeNew(name string) error {
	return m.publish(name, nil, createPrivateFile)
}

// write rewrites this process's marker, with the namespace's identity once recorded.
func (m *labMarkers) write(name string, id *netnsIdentity) error {
	return m.publish(name, id, writePrivateFile)
}

func (m *labMarkers) publish(name string, id *netnsIdentity, publish func(string, []byte) error) error {
	data, err := json.Marshal(labMarker{
		Version:   labMarkerVersion,
		Name:      name,
		PID:       m.pid,
		PIDStart:  m.start,
		CreatedAt: m.now().UTC(),
		Identity:  id,
	})
	if err != nil {
		return err
	}

	if err := publish(m.path(name), append(data, '\n')); err != nil {
		return fmt.Errorf("write ownership marker for %s: %w", name, err)
	}

	return nil
}

func (m *labMarkers) remove(name string) error {
	err := os.Remove(m.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	return err
}

func (m *labMarkers) read(name string) (labMarker, bool, error) {
	data, err := readPrivateFile(m.path(name), 4096)
	if errors.Is(err, os.ErrNotExist) {
		return labMarker{}, false, nil
	}

	if err != nil {
		return labMarker{}, false, err
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	var marker labMarker
	if err := decoder.Decode(&marker); err != nil {
		return labMarker{}, false, fmt.Errorf("parse marker for %s: %w", name, err)
	}

	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return labMarker{}, false, fmt.Errorf("parse marker for %s: trailing data", name)
	}

	legacy := marker.Version == legacyLabMarkerVersion && marker.Identity == nil
	current := marker.Version == labMarkerVersion && (marker.Identity == nil || marker.Identity.valid())

	if !legacy && !current || marker.Name != name || marker.PID <= 0 || marker.PIDStart == "" {
		return labMarker{}, false, fmt.Errorf("marker for %s is malformed", name)
	}

	return marker, true, nil
}

func (m *labMarkers) names() ([]string, error) {
	entries, err := os.ReadDir(m.dir)
	if errors.Is(err, os.ErrNotExist) {
		// A dangling link is unreadable, never an absent directory.
		_, lerr := os.Lstat(m.dir)
		if lerr == nil {
			return nil, fmt.Errorf("marker directory %s is a dangling link", m.dir)
		}

		if !errors.Is(lerr, os.ErrNotExist) {
			return nil, lerr
		}

		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	var names []string
	for _, entry := range entries {
		// Any type: a link or directory here is unreadable, never an absent marker.
		name, ok := strings.CutSuffix(entry.Name(), ".json")
		if ok && managedNamespace(name) {
			names = append(names, name)
		}
	}

	return names, nil
}

// processStartTime returns field 22 of /proc/<pid>/stat (start time in clock ticks since boot),
// which together with the PID identifies a process even after PID reuse.
func processStartTime(pid int) (string, error) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", err
	}

	return parseProcStatStart(string(data))
}

func parseProcStatStart(stat string) (string, error) {
	// The command name (field 2) is in parentheses and may contain spaces or ')'.
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return "", errors.New("malformed /proc stat")
	}

	fields := strings.Fields(stat[end+1:])

	// fields[0] is field 3 (state), so field 22 is fields[19].
	if len(fields) < 20 {
		return "", errors.New("malformed /proc stat")
	}

	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return "", errors.New("malformed /proc stat start time")
	}

	return fields[19], nil
}

func processAlive(pid int, start string) bool {
	return processAliveFrom(processStartTime, pid, start)
}

// processAliveFrom calls an owner dead only when its process is gone or its PID now names another
// process. A stat it cannot read or parse proves nothing, so the owner counts as alive.
func processAliveFrom(read func(int) (string, error), pid int, start string) bool {
	current, err := read(pid)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return false
	}

	return err != nil || current == start
}
