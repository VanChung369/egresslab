package agent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// removeManagedTunnel holds namespace's guard and the read lock, so other namespaces' probes and
// traffic windows go on; only a link found in the root namespace takes the write lock.
func (b *ManagedTunnelBackend) removeManagedTunnel(ctx context.Context, namespace string, missingOK bool) error {
	if !labNamePattern.MatchString(namespace) {
		return ErrManagedTunnelUncertain
	}

	ctx, cancel := context.WithTimeout(ctx, managedTunnelCleanupTimeout)
	defer cancel()

	release, err := b.sealed.manager.lockProbeNamespace(ctx, namespace)
	if err != nil {
		return errors.Join(ErrManagedTunnelUncertain, err)
	}
	defer release()

	// A route's lab may be retiring: its removal settles that before any ownership refusal.
	if missingOK {
		_, owned := b.sealed.manager.owned[namespace]
		if _, retiring := b.sealed.manager.retiring[namespace]; !owned && (!retiring || b.trackedRoute(namespace) == nil) {
			return fmt.Errorf("%w: namespace not owned", ErrManagedTunnelUncertain)
		}
	}

	// A route's removal deletes its hop namespace, which needs the write lock.
	if r := b.trackedRoute(namespace); r != nil {
		r.fault()
		release()

		return b.cleanupRouteAttempt(ctx, r)
	}

	t := b.trackedTunnel(namespace)
	if t == nil {
		if missingOK {
			return nil
		}

		return ErrNoManagedTunnel
	}

	t.faulted = true

	err = b.disconnectManagedLocked(ctx, t, false)
	if !errors.Is(err, errManagedRootCleanup) {
		return err
	}

	// t stays faulted, so no window or probe of namespace uses it meanwhile.
	release()

	return b.cleanupRootAttempt(ctx, t)
}

// cleanupRootAttempt removes expected, whose link is in the root namespace, under the write lock,
// unless another cleanup already did or it was replaced.
func (b *ManagedTunnelBackend) cleanupRootAttempt(ctx context.Context, expected *managedTunnel) error {
	unlock, err := b.lockTopology(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	current := b.trackedTunnel(expected.namespace)
	if current == nil {
		return nil
	}

	if current != expected || current.generation != expected.generation || !current.faulted {
		return fmt.Errorf("%w: root cleanup ownership changed", ErrManagedTunnelUncertain)
	}

	return b.disconnectLocked(ctx, current)
}

// lockTopology takes manager.mu's write lock for a connect or a cleanup, until ctx ends. While it waits
// no new namespace guard is given, as for a writer blocked in Lock, so steady probes and windows in
// other labs cannot keep it out.
func (b *ManagedTunnelBackend) lockTopology(ctx context.Context) (func(), error) {
	m := b.sealed.manager

	release := m.holdOffGuards()
	defer release()

	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()

	for !m.mu.TryLock() {
		select {
		case <-ctx.Done():
			return nil, errors.Join(ErrManagedTunnelUncertain, ctx.Err())
		case <-tick.C:
		}
	}

	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return nil, errors.Join(ErrManagedTunnelUncertain, err)
	}

	return m.mu.Unlock, nil
}
