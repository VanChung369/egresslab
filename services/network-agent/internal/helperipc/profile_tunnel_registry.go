package helperipc

import "sync/atomic"

// A published snapshot's map is never changed; the states it points to keep their own locking rules.
type profileTunnelSnapshot struct {
	byProfile map[string]*profileTunnelState
}

// single returns the one published state, or nil for anything else, while there is one tunnel at most.
func (s *profileTunnelSnapshot) single() *profileTunnelState {
	if s == nil || len(s.byProfile) != 1 {
		return nil
	}

	for profileID, state := range s.byProfile {
		if profileID != "" && state != nil && state.tunnelProfile == profileID {
			return state
		}
	}

	return nil
}

// profileTunnelRegistry holds one state per tunnel attempt, by profile; still at most one. byProfile
// needs LabLifecycle.mu. published is a copy of it, for the proxy paths without that lock; a state
// found there authorizes nothing by itself.
type profileTunnelRegistry struct {
	byProfile map[string]*profileTunnelState
	published atomic.Pointer[profileTunnelSnapshot]

	idle profileTunnelState // never written with no tunnel registered; checked, and contained
}

// publishLocked copies the map, not the states. The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) publishLocked() {
	if len(r.byProfile) == 0 {
		r.published.Store(nil)
		return
	}

	snapshot := &profileTunnelSnapshot{byProfile: make(map[string]*profileTunnelState, len(r.byProfile))}
	for profileID, state := range r.byProfile {
		snapshot.byProfile[profileID] = state
	}

	r.published.Store(snapshot)
}

func (r *profileTunnelRegistry) lookupPublished(profileID string) *profileTunnelState {
	snapshot := r.published.Load()
	if snapshot == nil {
		return nil
	}

	return snapshot.byProfile[profileID]
}

func (r *profileTunnelRegistry) publishedSingle() *profileTunnelState {
	return r.published.Load().single()
}

// publishedPlane is the plane a release's preemption watches, without the lock.
func (r *profileTunnelRegistry) publishedPlane() *proxyPlane {
	if state := r.publishedSingle(); state != nil {
		return state.proxyPlane.Load()
	}

	return nil
}

// The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) getLocked(profileID string) (*profileTunnelState, bool) {
	state, ok := r.byProfile[profileID]
	return state, ok
}

// validatePublishedLocked reports a published membership that differs from the map. Nothing
// republishes to hide that. The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) validatePublishedLocked() error {
	snapshot := r.published.Load()

	if snapshot == nil {
		if len(r.byProfile) != 0 {
			return errLabUncertain
		}

		return nil
	}

	// An empty map is published as nil, never as an empty copy.
	if len(snapshot.byProfile) == 0 || len(snapshot.byProfile) != len(r.byProfile) {
		return errLabUncertain
	}

	for profileID, state := range r.byProfile {
		if published, exists := snapshot.byProfile[profileID]; !exists || published != state {
			return errLabUncertain
		}
	}

	return nil
}

func (r *profileTunnelRegistry) idleCleanLocked() bool {
	i := &r.idle

	return i.tunnelProfile == "" && i.namespace == "" && i.verifiedEvidence == nil && i.localCandidate == nil &&
		i.preparedLease == nil && i.candidateGeneration == "" && !i.candidateGenerationContradicted &&
		i.proxyPlane.Load() == nil
}

// singleStateLocked returns the one registered attempt, or nil with none, after checking the
// published copy. The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) singleStateLocked() (*profileTunnelState, error) {
	if err := r.validatePublishedLocked(); err != nil {
		return nil, err
	}

	switch len(r.byProfile) {
	case 0:
		if !r.idleCleanLocked() {
			return nil, errLabUncertain
		}

		return nil, nil
	case 1:
		for profileID, state := range r.byProfile {
			if state == nil || profileID == "" || state.tunnelProfile != profileID || state.namespace == "" {
				return nil, errLabUncertain
			}

			return state, nil
		}
	}

	return nil, errLabUncertain
}

// requireLocked returns the state of exactly lab's tunnel. The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) requireLocked(lab LabInfo) (*profileTunnelState, error) {
	state, err := r.singleStateLocked()
	if err != nil || state == nil || state.tunnelProfile != lab.ProfileID || state.namespace != lab.Namespace {
		return nil, errLabUncertain
	}

	return state, nil
}

// cleanupStateLocked returns lab's state for a cleanup: nil, nil for a lab with no tunnel, and an
// error for inconsistent ownership. The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) cleanupStateLocked(lab LabInfo) (*profileTunnelState, error) {
	state, err := r.singleStateLocked()
	if err != nil {
		return nil, err
	}

	if state != nil && state.tunnelProfile == lab.ProfileID && state.namespace == lab.Namespace {
		return state, nil
	}

	if lab.State == LabTunnelConfigured ||
		state != nil && (state.tunnelProfile == lab.ProfileID || state.namespace == lab.Namespace) {
		return nil, errLabUncertain
	}

	return nil, nil
}

// The caller must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) canClaimLocked() error {
	state, err := r.singleStateLocked()
	if err != nil {
		return err
	}

	if state != nil {
		return errTunnelSlotBusy
	}

	return nil
}

// claimLocked registers and publishes a new, empty state for lab's attempt, before any kernel
// change. The caller must hold LabLifecycle.mu.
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
	r.publishLocked()

	return state, nil
}

// retireLocked forgets state once its tunnel is confirmed gone, or was never created. The caller
// must hold LabLifecycle.mu.
func (r *profileTunnelRegistry) retireLocked(lab LabInfo, state *profileTunnelState) error {
	registered, err := r.requireLocked(lab)
	if err != nil || state == nil || registered != state || state.proxyPlane.Load() != nil {
		return errLabUncertain
	}

	delete(r.byProfile, lab.ProfileID)
	r.publishLocked()

	return nil
}
