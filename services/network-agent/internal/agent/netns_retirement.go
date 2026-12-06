package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// A namespace whose name is gone may live on while any process, file descriptor or socket holds it, so
// unlinking it, or finding it unlinked or replaced, only retires it. It is forgotten, and its marker
// removed, once the kernel proves it dead: its nsid then resolves to nothing. The death proof shows no
// new reference can appear, not that teardown finished; callers keep their own link inventories.

const retirePoll = 20 * time.Millisecond

// retireLocked stops owning name and keeps its identity until its death is proven. The caller holds
// manager.mu exclusively.
func (m *NetNSLabManager) retireLocked(name string) {
	m.retiring[name] = m.ids[name]
	delete(m.ids, name)
	delete(m.owned, name)
}

// retireIfGoneLocked answers a failed step on an owned namespace: a name now missing or holding another
// namespace retires it, done once settled; a name still holding it leaves cause standing. The caller
// holds manager.mu exclusively.
func (m *NetNSLabManager) retireIfGoneLocked(ctx context.Context, name string, cause error) error {
	state, err := m.nameStateLocked(ctx, name, true)
	if err != nil {
		return errors.Join(cause, err)
	}

	if state == nameSame {
		return cause
	}

	m.retireLocked(name)

	if err := m.settleLocked(ctx, name); err != nil {
		return errors.Join(cause, err)
	}

	return nil
}

// settleLocked forgets a retiring namespace once it is proven dead and its name is free; a marker that
// cannot be removed keeps it retiring, for a retry. The caller holds manager.mu exclusively.
func (m *NetNSLabManager) settleLocked(ctx context.Context, name string) error {
	if _, ok := m.retiring[name]; !ok {
		return nil
	}

	if err := m.requireDeadLocked(ctx, name); err != nil {
		return err
	}

	present, err := m.exists(name)
	if err != nil || present {
		return errors.Join(fmt.Errorf("%w: %s names another namespace; inspect it before removing it manually",
			ErrNetNSStateUncertain, name), err)
	}

	if err := m.removeMarker(name); err != nil {
		return err
	}

	delete(m.retiring, name)

	return nil
}

// deadLocked proves id's namespace gone: no live namespace has its nsid, or one of names holds that nsid
// now with another inode. A namespace keeps its nsid while it lives, so either rules it out; nothing
// else proves its death.
func (m *NetNSLabManager) deadLocked(ctx context.Context, id netnsIdentity, names []string) (bool, error) {
	held, err := m.identity.nsidHeld(id.NSID)
	if err != nil {
		return false, err
	}

	if !held {
		return true, nil
	}

	for _, name := range names {
		now, err := m.identity.identify(ctx, name, false)
		if err == nil && now.NSID == id.NSID && (now.Dev != id.Dev || now.Ino != id.Ino) {
			return true, nil
		}
	}

	return false, nil
}

// requireDeadLocked: name is not retiring, or its namespace is proven dead. Either way it stays as it
// is, for its own deletion to settle. The caller holds manager.mu.
func (m *NetNSLabManager) requireDeadLocked(ctx context.Context, name string) error {
	id, retiring := m.retiring[name]
	if !retiring {
		return nil
	}

	dead, err := m.deadLocked(ctx, id, slices.Sorted(maps.Keys(m.ids)))
	if err != nil || !dead {
		return errors.Join(fmt.Errorf("%w: %s lost its name but its namespace may live on", ErrNetNSStateUncertain, name), err)
	}

	return nil
}

// awaitSettledLocked polls a namespace it just unlinked until it settles, ctx ends or retireWait passes;
// a later retry polls again. The caller holds manager.mu exclusively.
func (m *NetNSLabManager) awaitSettledLocked(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, m.retireWait)
	defer cancel()

	tick := time.NewTicker(retirePoll)
	defer tick.Stop()

	for {
		err := m.settleLocked(ctx, name)
		if err == nil {
			return nil
		}

		select {
		case <-ctx.Done():
			return err
		case <-tick.C:
		}
	}
}

// unsettled: name is retiring, or owned without a recorded identity. The caller holds manager.mu.
func (m *NetNSLabManager) unsettled(name string) bool {
	_, retiring := m.retiring[name]
	_, owned := m.owned[name]
	_, known := m.ids[name]

	return retiring || owned && !known
}
