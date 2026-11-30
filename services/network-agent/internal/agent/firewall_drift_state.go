package agent

func (f *LabFirewall) markDrifted(namespace string) {
	f.driftMu.Lock()
	defer f.driftMu.Unlock()

	if f.drifted == nil {
		f.drifted = make(map[string]bool)
	}

	f.drifted[namespace] = true
}

func (f *LabFirewall) isDrifted(namespace string) bool {
	f.driftMu.RLock()
	defer f.driftMu.RUnlock()

	return f.drifted[namespace]
}

func (f *LabFirewall) clearDrift(namespace string) {
	f.driftMu.Lock()
	defer f.driftMu.Unlock()

	delete(f.drifted, namespace)
}
