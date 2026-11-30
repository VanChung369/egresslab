package agent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// removeManagedTunnel removes namespace's tunnel under its namespace guard and the read lock, so
// other namespaces' probes and traffic windows go on. Only a link found in the root namespace takes
// the write lock. With missingOK, an untracked tunnel is no error.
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

	if missingOK {
		if _, owned := b.sealed.manager.owned[namespace]; !owned {
			return fmt.Errorf("%w: namespace not owned", ErrManagedTunnelUncertain)
		}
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
	m := b.sealed.manager

	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()

	for !m.mu.TryLock() {
		select {
		case <-ctx.Done():
			return errors.Join(ErrManagedTunnelUncertain, ctx.Err())
		case <-tick.C:
		}
	}
	defer m.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return errors.Join(ErrManagedTunnelUncertain, err)
	}

	current := b.trackedTunnel(expected.namespace)
	if current == nil {
		return nil
	}

	if current != expected || current.generation != expected.generation || !current.faulted {
		return fmt.Errorf("%w: root cleanup ownership changed", ErrManagedTunnelUncertain)
	}

	return b.disconnectLocked(ctx, current)
}
