package agent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	isolationVerifyTimeout = 8 * time.Second
	quarantineTimeout      = 12 * time.Second
)

// Quarantine deletes the link before its underlay table. If deletion fails, it may force down the
// tracked link while retaining the table. An error means isolation still needs confirmation.
func (l *VPNEgressLab) Quarantine(ctx context.Context, namespace string) error {
	if l == nil || l.manager == nil || !labNamePattern.MatchString(namespace) {
		return errors.New("invalid VPN quarantine request")
	}

	l.manager.mu.Lock()
	defer l.manager.mu.Unlock()
	_, owned := l.manager.owned[namespace]
	tunnel, tracked := l.underlay[namespace]

	if !owned || !tracked {
		return fmt.Errorf("cannot quarantine an unowned or untracked tunnel %s", namespace)
	}

	err := l.disconnectLocked(ctx, namespace)
	if err == nil {
		return nil
	}

	// Emergency fallback, on its own deadline so an expired ctx cannot skip it.
	downCtx, cancel := context.WithTimeout(context.Background(), netNSCommandTimeout)
	defer cancel()
	if tunnel.linkUncertain || l.manager.unsettled(namespace) {
		return errors.Join(err, ErrNetNSStateUncertain)
	}
	if checkErr := l.manager.requireSameLocked(downCtx, namespace, true); checkErr != nil {
		return errors.Join(err, checkErr)
	}
	link, linkErr := l.diagnosticLinkNameLocked(downCtx, namespace, tunnel)
	if linkErr != nil || link == "" {
		return errors.Join(err, ErrNetNSStateUncertain, linkErr)
	}
	downErr := l.ip(downCtx, "-n", namespace, "link", "set", link, "down")

	if downErr != nil {
		return errors.Join(
			fmt.Errorf("disconnect tunnel: %w", err),
			fmt.Errorf("emergency interface down: %w", downErr),
		)
	}

	return fmt.Errorf("disconnect incomplete (%s was forced down; inspect manually): %w", link, err)
}

// WatchIsolation quarantines the tunnel on a failed or unverifiable check, sends one error and closes
// the channel; cancelling ctx closes it without an error. Polling cannot catch a change instantly: it
// is not a process-independent kill switch.
func (l *VPNEgressLab) WatchIsolation(ctx context.Context, namespace string, interval time.Duration) <-chan error {
	result := make(chan error, 1)

	go func() {
		defer close(result)

		if l == nil || l.firewall == nil || !labNamePattern.MatchString(namespace) || interval <= 0 {
			result <- errors.New("invalid VPN isolation monitor configuration")
			return
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			if ctx.Err() != nil {
				return
			}

			verifyCtx, cancel := context.WithTimeout(ctx, isolationVerifyTimeout)
			err := l.verifyProbeIsolation(verifyCtx, namespace)
			cancel()

			// A check cut short by cancellation is not evidence of drift.
			if ctx.Err() != nil {
				return
			}

			if err != nil {
				cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), quarantineTimeout)
				quarantineErr := l.Quarantine(cleanupCtx, namespace)
				cleanupCancel()

				if quarantineErr != nil {
					result <- errors.Join(err, fmt.Errorf("emergency quarantine failed: %w", quarantineErr))
				} else {
					result <- fmt.Errorf("isolation drift detected; tunnel quarantined: %w", err)
				}

				return
			}

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	return result
}
