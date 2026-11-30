package agent

import "sync"

// tryLockTrafficNamespace keeps the topology stable and owns namespace's traffic window, without
// waiting: a topology writer, holding or waiting for the lock, goes first. The release runs once.
func (m *NetNSLabManager) tryLockTrafficNamespace(namespace string) (func(), bool) {
	if !m.mu.TryRLock() {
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
