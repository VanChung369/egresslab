package agent

import (
	"context"
	"fmt"
)

// On failure the tunnel stays tracked and faulted, and Disconnect can be retried.
func (b *ManagedTunnelBackend) Disconnect(ctx context.Context, namespace string) error {
	return b.removeManagedTunnel(ctx, namespace, false)
}

// CleanupStage returns nil when nothing is tracked for namespace; it does not prove the namespace
// clean. A failure keeps the tunnel or route tracked.
func (b *ManagedTunnelBackend) CleanupStage(ctx context.Context, namespace string) error {
	return b.removeManagedTunnel(ctx, namespace, true)
}

// disconnectLocked is for a connect's rollback and a tunnel link left in the root namespace.
// The caller must hold manager.mu.
func (b *ManagedTunnelBackend) disconnectLocked(ctx context.Context, t *managedTunnel) error {
	return b.disconnectManagedLocked(ctx, t, true)
}

// disconnectManagedLocked removes a single-hop tunnel. It releases the underlay table only once a fresh
// inventory no longer finds the link it deleted: a link that vanished on its own is no proof of a clean
// removal. The caller holds manager.mu, or its read lock with t's namespace guard; a root link needs the
// write lock (allowRoot).
func (b *ManagedTunnelBackend) disconnectManagedLocked(ctx context.Context, t *managedTunnel, allowRoot bool) error {
	l := b.vpn

	if t == nil || t.route != nil || b.trackedTunnel(t.namespace) != t || !t.faulted {
		return ErrManagedTunnelUncertain
	}

	if _, owned := b.sealed.manager.owned[t.namespace]; !owned {
		return fmt.Errorf("%w: namespace no longer owned", ErrManagedTunnelUncertain)
	}

	// An inventory of another namespace at that name would miss the link and release the table.
	if err := b.sealed.manager.requireSameLocked(ctx, t.namespace, true); err != nil {
		return fmt.Errorf("%w: %w", ErrManagedTunnelUncertain, err)
	}

	// Missing after a failed install: the nft command may still have created the table.
	underlay, exists := l.trackedUnderlay(t.namespace)
	if !exists || underlay.table != t.table || underlay.mark != t.mark {
		return fmt.Errorf("%w: underlay policy not confirmed", ErrManagedTunnelUncertain)
	}

	location, err := b.locateLocked(ctx, t)
	if err != nil {
		return err
	}

	if !t.linkRemoved {
		if location == nil {
			return fmt.Errorf("%w: tunnel link not found", ErrManagedTunnelUncertain)
		}

		if location.namespace == "" && !allowRoot {
			return errManagedRootCleanup
		}

		args := []string{"link", "del", "dev", location.name}
		if location.namespace != "" {
			args = append([]string{"-n", location.namespace}, args...)
		}

		if err := l.ip(ctx, args...); err != nil {
			return fmt.Errorf("remove tunnel link: %w", err)
		}

		if location, err = b.locateLocked(ctx, t); err != nil {
			return err
		}

		if location != nil {
			return fmt.Errorf("%w: tunnel link still present", ErrManagedTunnelUncertain)
		}

		t.linkRemoved = true
	}

	if location != nil {
		return fmt.Errorf("%w: removed tunnel link reappeared", ErrManagedTunnelUncertain)
	}

	present, err := b.rootTablePresentLocked(ctx, underlay.table)
	if err != nil {
		return err
	}

	if present {
		if err := b.deleteRootTableLocked(ctx, underlay.table); err != nil {
			return err
		}
	}

	return b.retireManagedRecords(t, underlay)
}

func (b *ManagedTunnelBackend) removeUnderlayTable(ctx context.Context, table string) error {
	l := b.vpn

	l.manager.rootPolicyMu.Lock()
	defer l.manager.rootPolicyMu.Unlock()

	commandCtx, cancel := context.WithTimeout(ctx, netNSCommandTimeout)
	defer cancel()

	if err := l.rootNFT.run(commandCtx, fmt.Sprintf("delete table inet %s\n", table), false); err != nil {
		return fmt.Errorf("remove underlay policy %s: %w", table, err)
	}

	return nil
}
