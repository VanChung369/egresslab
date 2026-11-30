package agent

// The caller must hold manager.mu, either exclusively or with the namespace's guard.
func (b *ManagedTunnelBackend) trackedTunnel(namespace string) *managedTunnel {
	m := b.sealed.manager

	m.managedRecordsMu.RLock()
	defer m.managedRecordsMu.RUnlock()

	return b.tunnels[namespace]
}

func (l *VPNEgressLab) trackedUnderlay(namespace string) (underlayTunnel, bool) {
	l.manager.managedRecordsMu.RLock()
	defer l.manager.managedRecordsMu.RUnlock()

	policy, exists := l.underlay[namespace]

	return policy, exists
}

// retireManagedRecords forgets t and its underlay policy together, once the kernel confirmed both
// gone.
func (b *ManagedTunnelBackend) retireManagedRecords(t *managedTunnel, expected underlayTunnel) error {
	m := b.sealed.manager

	m.managedRecordsMu.Lock()
	defer m.managedRecordsMu.Unlock()

	current, exists := b.vpn.underlay[t.namespace]

	if b.tunnels[t.namespace] != t || !exists || current != expected || !t.linkRemoved || !t.faulted {
		return ErrManagedTunnelUncertain
	}

	delete(b.vpn.underlay, t.namespace)
	delete(b.tunnels, t.namespace)

	return nil
}
