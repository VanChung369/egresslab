//go:build linux

package transport

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/VanChung369/egresslab/services/network-agent/internal/strictjson"
)

var (
	ErrRecordExists  = errors.New("transport process record already exists")
	ErrRecordInvalid = errors.New("transport process record unreadable")
	ErrRecordOwner   = errors.New("transport process record belongs to another owner")
	ErrRecordLive    = errors.New("transport process not proven gone")
)

const processRecordVersion = 1

// storedRecord is the on-disk form of a ProcessRecord. It holds no credential. A pending record (no
// process yet) is published before the child starts, so a crash in between leaves a record, never nothing.
type storedRecord struct {
	Version    int     `json:"version"`
	Profile    string  `json:"profile"`
	Lab        string  `json:"lab"`
	Generation string  `json:"generation"`
	Role       HopRole `json:"role"`
	Device     uint64  `json:"executable_device"`
	Inode      uint64  `json:"executable_inode"`
	BootID     string  `json:"boot_id,omitempty"`
	PID        int     `json:"pid,omitempty"`
	StartTime  uint64  `json:"start_time,omitempty"`
}

func storeRecord(r ProcessRecord) storedRecord {
	return storedRecord{
		Version: processRecordVersion, Profile: r.Owner.ProfileID, Lab: r.Owner.LabNamespace,
		Generation: r.Owner.Generation, Role: r.Owner.Role, Device: r.Executable.Device, Inode: r.Executable.Inode,
		BootID: r.Process.BootID, PID: r.Process.PID, StartTime: r.Process.StartTime,
	}
}

func (s storedRecord) record() ProcessRecord {
	return ProcessRecord{
		Owner:      Owner{ProfileID: s.Profile, LabNamespace: s.Lab, Generation: s.Generation, Role: s.Role},
		Process:    ProcessIdentity{BootID: s.BootID, PID: s.PID, StartTime: s.StartTime},
		Executable: FileIdentity{Device: s.Device, Inode: s.Inode},
	}
}

func (s storedRecord) pending() bool {
	return s.BootID == "" && s.PID == 0 && s.StartTime == 0
}

func (s storedRecord) valid() bool {
	r := s.record()
	return s.Version == processRecordVersion && r.Owner.Valid() && r.Executable != (FileIdentity{}) &&
		(s.pending() || r.Process.valid())
}

// processStore keeps one record per lab and role in dir. The caller holds the lab's ownership lock.
// On tmpfs (K.E: /run) records end with the boot, like the children they describe.
type processStore struct {
	dir string
}

func (p processStore) path(owner Owner) string {
	return filepath.Join(p.dir, owner.LabNamespace+"."+string(owner.Role)+".json")
}

// reserve publishes a pending record before the child starts, never replacing any record.
func (p processStore) reserve(owner Owner, executable FileIdentity) error {
	pending := storeRecord(ProcessRecord{Owner: owner, Executable: executable})
	if !pending.valid() {
		return ErrRecordInvalid
	}
	return p.write(pending, os.Link)
}

// commit replaces this owner's pending record with the started child's, then reads it back.
func (p processStore) commit(record ProcessRecord) error {
	stored, found, err := p.load(record.Owner)
	if err != nil || !found {
		return errors.Join(ErrRecordInvalid, err)
	}
	if stored.record().Owner != record.Owner {
		return ErrRecordOwner
	}
	if !stored.pending() || stored.record().Executable != record.Executable || !record.valid() {
		return ErrRecordInvalid
	}
	return p.write(storeRecord(record), os.Rename)
}

func (p processStore) write(record storedRecord, publish func(tmp, path string) error) error {
	data, err := json.Marshal(record)
	if err != nil {
		return ErrRecordInvalid
	}
	path := p.path(record.record().Owner)
	if err := publishRecordFile(path, append(data, '\n'), publish); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrRecordExists
		}
		return errors.Join(ErrRecordInvalid, err)
	}
	saved, found, err := p.load(record.record().Owner)
	if err != nil || !found || saved != record {
		return ErrRecordInvalid
	}
	return nil
}

// load reads the record in owner's slot, which may belong to another profile or generation.
func (p processStore) load(owner Owner) (storedRecord, bool, error) {
	if !owner.Valid() {
		return storedRecord{}, false, ErrRecordInvalid
	}
	data, err := readRecordFile(p.path(owner))
	if errors.Is(err, os.ErrNotExist) {
		return storedRecord{}, false, nil
	}
	if err != nil || strictjson.RejectRepeatedKeys(data) != nil {
		return storedRecord{}, false, ErrRecordInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var stored storedRecord
	if decoder.Decode(&stored) != nil || decoder.Decode(&struct{}{}) != io.EOF || !stored.valid() ||
		stored.Lab != owner.LabNamespace || stored.Role != owner.Role {
		return storedRecord{}, false, ErrRecordInvalid
	}
	return stored, true, nil
}

// inspect is Absent only for this owner's record whose process is proven gone, or no record at all.
// Pending, unreadable or another owner's: Unknown, so the reservation stays held.
func (p processStore) inspect(owner Owner) Observation {
	stored, found, err := p.load(owner)
	switch {
	case err != nil || (found && (stored.record().Owner != owner || stored.pending())):
		return Observation{Owner: owner, State: ResourcesUnknown}
	case !found:
		return Observation{Owner: owner, State: ResourcesAbsent}
	}
	return inspectProcessRecord(stored.record())
}

// abandon removes this owner's pending record. Only start calls it: after startChild's own error, which
// leaves no process, or once the child is reaped.
func (p processStore) abandon(owner Owner) error {
	stored, found, err := p.load(owner)
	switch {
	case err != nil:
		return err
	case !found:
		return nil
	case stored.record().Owner != owner:
		return ErrRecordOwner
	case !stored.pending():
		return ErrRecordLive
	}
	return p.remove(owner)
}

// clear removes this owner's record once its process is proven gone. That is not proof the
// child's sockets or rules are gone: the caller has checked those before.
func (p processStore) clear(owner Owner) error {
	stored, found, err := p.load(owner)
	switch {
	case err != nil:
		return err
	case !found:
		return nil
	case stored.record().Owner != owner:
		return ErrRecordOwner
	case stored.pending() || classifyProcess(stored.record()) != ResourcesAbsent:
		return ErrRecordLive
	}
	return p.remove(owner)
}

func (p processStore) remove(owner Owner) error {
	if err := os.Remove(p.path(owner)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrRecordInvalid, err)
	}
	return nil
}
