package agent

import (
	"context"
	"errors"
	"sync"
	"time"
)

var errNotLabNamespace = errors.New("not a lab namespace")

// tryLockTrafficNamespace takes the read lock and namespace's guard, without waiting: a topology
// writer, holding or waiting for the lock, goes first. The holder may remove its own namespace's
// tunnel, never another's. The release runs once.
func (m *NetNSLabManager) tryLockTrafficNamespace(namespace string) (func(), bool) {
	if !labNamePattern.MatchString(namespace) || !m.mu.TryRLock() {
		return nil, false
	}

	m.windowMu.Lock()

	if _, exists := m.windows[namespace]; exists {
		m.windowMu.Unlock()
		m.mu.RUnlock()

		return nil, false
	}

	if m.windows == nil {
		m.windows = make(map[string]struct{})
	}

	m.windows[namespace] = struct{}{}
	m.windowMu.Unlock()

	var once sync.Once

	return func() {
		once.Do(func() {
			m.windowMu.Lock()
			delete(m.windows, namespace)
			m.windowMu.Unlock()

			m.mu.RUnlock()
		})
	}, true
}

// lockProbeNamespace waits for namespace's guard, which traffic windows, probes and cleanups share,
// until ctx ends.
func (m *NetNSLabManager) lockProbeNamespace(ctx context.Context, namespace string) (func(), error) {
	// Only a lab has a guard: a route's hop namespace is reached through its lab.
	if !labNamePattern.MatchString(namespace) {
		return nil, errNotLabNamespace
	}

	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()

	for {
		if release, ok := m.tryLockTrafficNamespace(namespace); ok {
			if err := ctx.Err(); err != nil {
				release()
				return nil, err
			}

			return release, nil
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}
