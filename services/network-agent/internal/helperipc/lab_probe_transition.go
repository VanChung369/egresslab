package helperipc

// beginProbe marks lab faulted for the probe's duration, and the probe as running, in one critical
// section: no snapshot sees the transient state as settled. The caller holds the profile's guard.
func (r *labRegistry) beginProbe(lab LabInfo) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.probing == nil {
		r.probing = make(map[string]struct{})
	}

	r.probing[lab.ProfileID] = struct{}{}

	lab.State = LabFaulted
	r.labs[lab.ProfileID] = lab
}

func (r *labRegistry) endProbe(profileID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.probing, profileID)
}
