//go:build linux

package transport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// RelayStoreDir is created by install-runtime.py; nothing at runtime creates it.
const RelayStoreDir = "/var/lib/egresslab/transport"

// RelayStore is the opened record folder and the account only relays run as.
type RelayStore struct {
	store processStore
	scan  slotScan
}

// OpenRelayStore refuses a folder that is missing, not root's own or open to others, and root's IDs.
func OpenRelayStore(dir string, uid, gid uint32) (*RelayStore, error) {
	if !(childCredentials{uid: uid, gid: gid}).valid() {
		return nil, ErrInvalidOwner
	}
	store, err := openProcessStore(dir)
	if err != nil {
		return nil, err
	}
	return &RelayStore{store: store, scan: slotScan{uid: uid, gid: gid}}, nil
}

// RetireAll is a restarted helper's pass before it serves. A relay outlives its helper with nothing
// else of the route, so every slot found by record or by tag is retired. A slot it cannot prove empty
// (a pending record whose writer runs, a process of the account without a valid tag), or an entry
// that is not a record, is left as found and reported with ErrTransportRetirementUnconfirmed; Prepare
// refuses that slot meanwhile.
func (r *RelayStore) RetireAll(ctx context.Context) error {
	slots, err := r.slots()
	errs := []error{err}
	for _, slot := range slots {
		p := &managedProcess{binding: Binding{owner: slot}, store: r.store, grace: childStopGrace, scan: r.scan}
		if err := p.recoverSlot(ctx); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", strings.TrimSuffix(slotPrefix(slot), slotSeparator), err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return errors.Join(ErrTransportRetirementUnconfirmed, err)
	}
	return nil
}

// slots names each slot holding a record file or a tagged process by its lab and role only.
func (r *RelayStore) slots() ([]Owner, error) {
	err := r.store.check()
	entries, readErr := os.ReadDir(r.store.dir)
	if errors.Join(err, readErr, r.store.check()) != nil {
		return nil, ErrRecordInvalid
	}
	var slots []Owner
	var errs []error
	for _, entry := range entries {
		// A crash mid-write left it; no other helper runs, and it names nothing a record or tag does not.
		if temporary, _ := filepath.Match(recordTempGlob, entry.Name()); temporary && entry.Type().IsRegular() {
			errs = append(errs, os.Remove(filepath.Join(r.store.dir, entry.Name())))
			continue
		}
		slot, ok := recordSlot(entry.Name())
		if !ok {
			errs = append(errs, fmt.Errorf("%s: %w", entry.Name(), ErrRecordInvalid))
			continue
		}
		slots = append(slots, slot)
	}
	tagged, err := r.scan.find("")
	closeSlotProcesses(tagged)
	for _, process := range tagged {
		owner, _ := parseSlotTag(process.tag)
		if slot := (Owner{LabNamespace: owner.LabNamespace, Role: owner.Role}); !slices.Contains(slots, slot) {
			slots = append(slots, slot)
		}
	}
	return slots, errors.Join(append(errs, err)...)
}

func recordSlot(name string) (Owner, bool) {
	lab, role, _ := strings.Cut(strings.TrimSuffix(name, recordSuffix), slotSeparator)
	slot := Owner{LabNamespace: lab, Role: HopRole(role)}
	return slot, validSlot(slot) && filepath.Base(processStore{}.path(slot)) == name
}

func validSlot(owner Owner) bool {
	return helperauth.ValidLabNamespace(owner.LabNamespace) && owner.Role.valid()
}
