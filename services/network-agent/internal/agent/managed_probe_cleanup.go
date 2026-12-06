package agent

import (
	"context"
	"errors"
	"fmt"
)

// cleanupFailedProbe's caller still holds t's namespace guard and the read lock from the probe's start,
// so nothing replaces the tunnel in between. A link in the root namespace is left for CleanupStage.
func (b *ManagedTunnelBackend) cleanupFailedProbe(t *managedTunnel) error {
	if t == nil {
		return ErrManagedTunnelUncertain
	}

	// Deleting a route's hop namespace needs the write lock, which the caller's read lock excludes.
	if t.route != nil {
		t.route.fault()
		return errors.Join(ErrManagedTunnelUncertain, errRouteCleanupDeferred)
	}

	current := b.trackedTunnel(t.namespace)
	if current == nil {
		return nil
	}

	if current != t || current.generation != t.generation || !current.faulted {
		return fmt.Errorf("%w: failed probe ownership changed", ErrManagedTunnelUncertain)
	}

	ctx, cancel := context.WithTimeout(context.Background(), managedTunnelCleanupTimeout)
	defer cancel()

	err := b.disconnectManagedLocked(ctx, current, false)
	if errors.Is(err, errManagedRootCleanup) {
		return errors.Join(ErrManagedTunnelUncertain, err)
	}

	return err
}
