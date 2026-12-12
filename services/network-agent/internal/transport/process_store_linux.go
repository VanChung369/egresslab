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
	ErrStoreNotInitialized = errors.New("transport process store not initialized")

	ErrRecordExists  = errors.New("transport process record already exists")
	ErrRecordInvalid = errors.New("transport process record unreadable")
	ErrRecordOwner   = errors.New("transport process record belongs to another owner")
	ErrRecordLive    = errors.New("transport process not proven gone")
)

const processRecordVersion = 2

// storedRecord is the on-disk form of a ProcessRecord and of the helper that wrote it. It holds no
// credential. A pending record (no process yet) is published before the child starts, so a crash in
// between leaves a record, never nothing.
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
	WriterBoot string  `json:"writer_boot_id"`
	WriterPID  int     `json:"writer_pid"`
	WriterTime uint64  `json:"writer_start_time"`
}

func storeRecord(r ProcessRecord, writer ProcessIdentity) storedRecord {
	return storedRecord{
		Version: processRecordVersion, Profile: r.Owner.ProfileID, Lab: r.Owner.LabNamespace,
		Generation: r.Owner.Generation, Role: r.Owner.Role, Device: r.Executable.Device, Inode: r.Executable.Inode,
		BootID: r.Process.BootID, PID: r.Process.PID, StartTime: r.Process.StartTime,
		WriterBoot: writer.BootID, WriterPID: writer.PID, WriterTime: writer.StartTime,
	}
}

func (s storedRecord) writer() ProcessIdentity {
	return ProcessIdentity{BootID: s.WriterBoot, PID: s.WriterPID, StartTime: s.WriterTime}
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
		s.writer().valid() && (s.pending() || r.Process.valid())
}

// gone holds once the recorded process is proven gone, or for a pending record, which names none, its
// writer. Every child that writer started either died with it while still root (Pdeathsig), or had
// already turned to the relay account, where the scan sees it: only a scan after this proves a slot empty.
func (s storedRecord) gone() bool {
	if s.pending() {
		return errors.Is(processPresent(s.writer()), errProcessGone)
	}
	return classifyProcess(s.record()) == ResourcesAbsent
}

// processStore keeps one record per lab and role in its folder, held open, and writes as this process.
// The caller holds the lab's ownership lock. On disk (RelayStoreDir): a record of an earlier boot or
// helper is proven Absent by boot ID, PID and start time, a pending one by its writer's.
type processStore struct {
	recordFolder
	writer ProcessIdentity
}

// openProcessStore uses an existing folder and never creates one, so a missing folder is never read as empty.
// ErrStoreNotInitialized cannot tell a folder never made from one removed: a caller that expects a
// record (it holds a reservation for a relay) must take it as Unknown. A folder swapped while no store
// is open cannot be seen.
func openProcessStore(dir string) (processStore, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return processStore{}, ErrRecordInvalid
	}
	folder, err := openRecordFolder(dir)
	if errors.Is(err, os.ErrNotExist) {
		return processStore{}, ErrStoreNotInitialized
	}
	if err != nil {
		return processStore{}, ErrRecordInvalid
	}
	writer, err := captureProcess(os.Getpid())
	if err != nil {
		return processStore{}, errors.Join(ErrProcessIdentity, folder.close())
	}
	return processStore{recordFolder: folder, writer: writer}, nil
}

func (p processStore) path(owner Owner) string {
	return filepath.Join(p.dir, owner.LabNamespace+slotSeparator+string(owner.Role)+recordSuffix)
}

// reserve publishes a pending record before the child starts, never replacing any record.
func (p processStore) reserve(owner Owner, executable FileIdentity) error {
	pending := storeRecord(ProcessRecord{Owner: owner, Executable: executable}, p.writer)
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
	return p.write(storeRecord(record, stored.writer()), os.Rename)
}

func (p processStore) write(record storedRecord, publish func(tmp, path string) error) error {
	data, err := json.Marshal(record)
	if err != nil {
		return ErrRecordInvalid
	}
	path := p.path(record.record().Owner)
	if err := publishRecordFile(p.recordFolder, path, append(data, '\n'), publish); err != nil {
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

// load reads the record in owner's slot, which may belong to another profile or generation. Unlike the
// other methods it takes an owner naming only the slot, which recovery uses.
func (p processStore) load(owner Owner) (storedRecord, bool, error) {
	if !validSlot(owner) {
		return storedRecord{}, false, ErrRecordInvalid
	}
	data, err := readRecordFile(p.recordFolder, p.path(owner))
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

// inspect is Absent only for this owner's record whose process is proven gone, or no record in the held
// folder. Pending (even with its writer gone: only a retirement scans for its child), unreadable,
// another owner's or a folder that is missing or swapped: Unknown, so the reservation stays held.
func (p processStore) inspect(owner Owner) Observation {
	stored, found, err := p.load(owner)
	switch {
	case err != nil || !owner.Valid() || (found && (stored.record().Owner != owner || stored.pending())):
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
	case !owner.Valid():
		return ErrRecordInvalid
	case !found:
		return nil
	case stored.record().Owner != owner:
		return ErrRecordOwner
	case !stored.pending():
		return ErrRecordLive
	}
	return p.remove(owner)
}

// clear removes this owner's record once gone holds. That is not proof the child's sockets or rules are
// gone: the caller has checked those before.
func (p processStore) clear(owner Owner) error {
	stored, found, err := p.load(owner)
	switch {
	case err != nil:
		return err
	case !owner.Valid():
		return ErrRecordInvalid
	case !found:
		return nil
	case stored.record().Owner != owner:
		return ErrRecordOwner
	case !stored.gone():
		return ErrRecordLive
	}
	return p.remove(owner)
}

func (p processStore) remove(owner Owner) error {
	err := p.within(func() error {
		if err := os.Remove(p.path(owner)); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
	if err != nil {
		return errors.Join(ErrRecordInvalid, err)
	}
	return nil
}
