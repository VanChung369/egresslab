package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
)

// netnsIdentity names one namespace while it lives. Dev and Ino are its nsfs inode and NSID the VM
// namespace's id for it, read through one handle; each can be reused once the namespace is gone.
// Token, a random alias set on its lo at creation, tells it from a later namespace reusing all three.
type netnsIdentity struct {
	Dev   uint64 `json:"dev"`
	Ino   uint64 `json:"ino"`
	NSID  int32  `json:"nsid"`
	Token string `json:"token"`
}

var identityTokenPattern = regexp.MustCompile(`^egresslab-[0-9a-f]{32}$`)

// valid: what a creation records. The kernel reports an unassigned nsid as -1.
func (id netnsIdentity) valid() bool {
	return id.Ino != 0 && id.NSID >= 0 && identityTokenPattern.MatchString(id.Token)
}

// same compares inode and nsid, and the token too when full.
func (id netnsIdentity) same(other netnsIdentity, full bool) bool {
	return id.Dev == other.Dev && id.Ino == other.Ino && id.NSID == other.NSID && (!full || id.Token == other.Token)
}

// netnsIdentifier reads namespaces by name. mark gives a namespace just created an nsid and a new token,
// which it returns; identify reads them back, the token only when full. A missing name is
// os.ErrNotExist. nsidHeld is false only when the kernel answers that no live namespace has nsid.
type netnsIdentifier interface {
	mark(ctx context.Context, name string) (string, error)
	identify(ctx context.Context, name string, full bool) (netnsIdentity, error)
	nsidHeld(nsid int32) (bool, error)
}

type nameState int

const (
	nameSame nameState = iota
	nameMissing
	nameReplaced
)

// recordIdentityLocked marks a namespace just created and records its identity, in memory and in its
// marker. A failure leaves it owned with what was read: an unknown identity refuses its deletion.
// The caller holds manager.mu exclusively.
func (m *NetNSLabManager) recordIdentityLocked(ctx context.Context, name string) error {
	token, err := m.identity.mark(ctx, name)

	var id netnsIdentity
	if err == nil {
		id, err = m.identity.identify(ctx, name, true)
	}

	// Another token: name now holds a namespace this call did not mark.
	if err == nil && (!id.valid() || id.Token != token) {
		err = errors.New("identity is not the one marked")
	}

	if err == nil {
		m.ids[name] = id

		if m.markers != nil {
			err = m.markers.write(name, &id)
		}
	}

	if err != nil {
		return fmt.Errorf("%w: record identity of %s: %w", ErrNetNSStateUncertain, name, err)
	}

	return nil
}

// nameStateLocked compares what name holds now with the identity recorded for it. The caller holds
// manager.mu.
func (m *NetNSLabManager) nameStateLocked(ctx context.Context, name string, full bool) (nameState, error) {
	want, ok := m.ids[name]
	if !ok {
		return 0, fmt.Errorf("%w: identity of %s unknown", ErrNetNSStateUncertain, name)
	}

	got, err := m.identity.identify(ctx, name, full)
	if errors.Is(err, os.ErrNotExist) {
		return nameMissing, nil
	}

	if err != nil {
		return 0, fmt.Errorf("%w: identify %s: %w", ErrNetNSStateUncertain, name, err)
	}

	if !got.same(want, full) {
		return nameReplaced, nil
	}

	return nameSame, nil
}

// requireSameLocked: name still holds the namespace this manager created. The caller holds manager.mu.
func (m *NetNSLabManager) requireSameLocked(ctx context.Context, name string, full bool) error {
	state, err := m.nameStateLocked(ctx, name, full)

	switch {
	case err != nil:
		return err
	case state == nameMissing:
		return fmt.Errorf("%w: %s lost its name", ErrNetNSStateUncertain, name)
	case state == nameReplaced:
		return fmt.Errorf("%w: %s now names another namespace", ErrNetNSStateUncertain, name)
	}

	return nil
}
