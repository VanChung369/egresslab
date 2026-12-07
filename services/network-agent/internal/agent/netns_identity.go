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

// netnsIdentifier resolves a name to its identity, including the token when full. A missing name
// is os.ErrNotExist. nsidHeld is false only when the kernel answers that no live namespace has nsid.
type netnsIdentifier interface {
	identify(ctx context.Context, name string, full bool) (netnsIdentity, error)
	nsidHeld(nsid int32) (bool, error)
}

type nameState int

const (
	nameSame nameState = iota
	nameMissing
	nameReplaced
)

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
