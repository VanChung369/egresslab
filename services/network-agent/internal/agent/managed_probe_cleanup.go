package agent

import (
	"context"
	"errors"
	"fmt"
)

// cleanupFailedProbe removes exactly the failed attempt t. The caller still holds t's namespace
// guard and the read lock, from the probe's start to the end of the cleanup, so nothing replaces
// the tunnel in between. A link in the root namespace is left for CleanupStage.
func (b *ManagedTunnelBackend) cleanupFailedProbe(t *managedTunnel) error {
	if t == nil {
		return ErrManagedTunnelUncertain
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
