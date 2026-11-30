package agent

import (
	"context"
	"fmt"
)

// cleanupFailedProbe removes exactly the failed attempt t, under the write lock. The caller marked t
// faulted and released its namespace guard and read lock first: a read lock is never upgraded. A
// replacement found meanwhile is left alone.
func (b *ManagedTunnelBackend) cleanupFailedProbe(t *managedTunnel) error {
	m := b.sealed.manager

	m.mu.Lock()
	defer m.mu.Unlock()

	if t == nil {
		return ErrManagedTunnelUncertain
	}

	current := b.tunnels[t.namespace]
	if current == nil {
		return nil
	}

	if current != t || current.generation != t.generation || !current.faulted {
		return fmt.Errorf("%w: failed probe ownership changed", ErrManagedTunnelUncertain)
	}

	ctx, cancel := context.WithTimeout(context.Background(), managedTunnelCleanupTimeout)
	defer cancel()

	return b.disconnectLocked(ctx, current)
}
