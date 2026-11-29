package helperipc

import "sync/atomic"

// profileTunnelRegistry holds one state per tunnel attempt, by profile; still at most one. Its map
// needs LabLifecycle.mu; active may also be read without it, by the proxy paths.
type profileTunnelRegistry struct {
	byProfile map[string]*profileTunnelState
	active    atomic.Pointer[profileTunnelState]

	idle profileTunnelState // what current returns while no tunnel is registered
}

func (r *profileTunnelRegistry) current() *profileTunnelState {
	if state := r.active.Load(); state != nil {
		return state
	}

	return &r.idle
}

// The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) getLocked(profileID string) (*profileTunnelState, bool) {
	state, ok := r.byProfile[profileID]
	return state, ok
}

// requireLocked returns the state of exactly lab's tunnel. The active check holds while there is
// one tunnel at most. The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) requireLocked(lab LabInfo) (*profileTunnelState, error) {
	state, exists := r.byProfile[lab.ProfileID]
	if !exists || state == nil || state.tunnelProfile != lab.ProfileID || state.namespace != lab.Namespace ||
		r.active.Load() != state || len(r.byProfile) != 1 {
		return nil, errLabUncertain
	}

	return state, nil
}

// singleStateLocked returns the one registered attempt, or nil with none, for the monitor and the
// traffic gate until they walk the registry. The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) singleStateLocked() (*profileTunnelState, error) {
	state := r.active.Load()

	if state == nil {
		if r.canClaimLocked() != nil {
			return nil, errLabUncertain
		}

		return nil, nil
	}

	if len(r.byProfile) != 1 || state.tunnelProfile == "" || state.namespace == "" ||
		r.byProfile[state.tunnelProfile] != state {
		return nil, errLabUncertain
	}

	return state, nil
}

// cleanupStateLocked returns lab's state for a cleanup: nil, nil for a lab with no tunnel, and an
// error for inconsistent ownership. The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) cleanupStateLocked(lab LabInfo) (*profileTunnelState, error) {
	active := r.active.Load()

	// One tunnel at most, still.
	if active == nil && len(r.byProfile) != 0 ||
		active != nil && (len(r.byProfile) != 1 || r.byProfile[active.tunnelProfile] != active) {
		return nil, errLabUncertain
	}

	if _, exists := r.byProfile[lab.ProfileID]; exists {
		return r.requireLocked(lab)
	}

	if lab.State == LabTunnelConfigured ||
		active != nil && (active.tunnelProfile == lab.ProfileID || active.namespace == lab.Namespace) {
		return nil, errLabUncertain
	}

	return nil, nil
}

// The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) canClaimLocked() error {
	if r.active.Load() != nil || len(r.byProfile) != 0 {
		return errTunnelSlotBusy
	}

	// The lifecycle never writes these with no tunnel registered.
	i := &r.idle
	if i.tunnelProfile != "" || i.verifiedEvidence != nil || i.localCandidate != nil || i.preparedLease != nil ||
		i.candidateGeneration != "" || i.candidateGenerationContradicted || i.proxyPlane.Load() != nil {
		return errLabUncertain
	}

	return nil
}

// claimLocked registers a new, empty state for lab's attempt, before any kernel change. The caller
// must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) claimLocked(lab LabInfo) (*profileTunnelState, error) {
	if err := r.canClaimLocked(); err != nil {
		return nil, err
	}

	if lab.ProfileID == "" || lab.Namespace == "" {
		return nil, errLabInvalid
	}

	state := &profileTunnelState{tunnelProfile: lab.ProfileID, namespace: lab.Namespace}

	if r.byProfile == nil {
		r.byProfile = make(map[string]*profileTunnelState)
	}

	r.byProfile[lab.ProfileID] = state
	r.active.Store(state)

	return state, nil
}

// retireLocked forgets state once its tunnel is confirmed gone, or was never created. The caller
// must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) retireLocked(lab LabInfo, state *profileTunnelState) error {
	if state == nil || r.byProfile[lab.ProfileID] != state || r.active.Load() != state ||
		state.tunnelProfile != lab.ProfileID || state.namespace != lab.Namespace || state.proxyPlane.Load() != nil {
		return errLabUncertain
	}

	delete(r.byProfile, lab.ProfileID)
	r.active.Store(nil)

	return nil
}
