package helperipc

import (
	"sync"
	"sync/atomic"
)

// A published snapshot's map is never changed; the states it points to keep their own locking rules.
type profileTunnelSnapshot struct {
	byProfile map[string]*profileTunnelState
}

// validate checks a published copy on its own, as the proxy fast path reads it without the lock.
func (s *profileTunnelSnapshot) validate(limit int) error {
	if s == nil {
		return nil
	}

	// An empty map is published as nil, never as an empty copy.
	if len(s.byProfile) == 0 {
		return errLabUncertain
	}

	return validateTunnelMembership(s.byProfile, limit)
}

// mu guards membership only; the states' fields need the lifecycle coordinator (see
// profileTunnelState). It is never held across kernel or network work, nor with retirementMu.
// Methods without "Registry" in their name take it: never call them while holding it. published is
// read without a lock by the proxy fast path.
type profileTunnelRegistry struct {
	mu sync.RWMutex

	byProfile map[string]*profileTunnelState
	published atomic.Pointer[profileTunnelSnapshot]

	// Immutable after the lifecycle's initialization. Zero keeps the single-tunnel limit.
	maxSlots int
}

func (r *profileTunnelRegistry) slotLimit() int {
	if r.maxSlots == 0 {
		return 1
	}

	return r.maxSlots
}

func validateTunnelMembership(states map[string]*profileTunnelState, limit int) error {
	if limit < 1 || limit > maxManagedLabs || len(states) > limit {
		return errLabUncertain
	}

	namespaces := make(map[string]struct{}, len(states))

	for profileID, state := range states {
		if profileID == "" || state == nil || state.tunnelProfile != profileID || state.namespace == "" {
			return errLabUncertain
		}

		if _, exists := namespaces[state.namespace]; exists {
			return errLabUncertain
		}

		namespaces[state.namespace] = struct{}{}
	}
	if len(states)+doubleHopCount(states) > limit {
		return errLabUncertain
	}

	return nil
}

func doubleHopCount(states map[string]*profileTunnelState) int {
	count := 0
	for _, state := range states {
		if state != nil && state.doubleHop {
			count++
		}
	}
	return count
}

func (r *profileTunnelRegistry) doubleHopCountLocked() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return doubleHopCount(r.byProfile)
}

// publishLocked requires the write lock.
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

func (r *profileTunnelRegistry) getLocked(profileID string) (*profileTunnelState, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	state, ok := r.byProfile[profileID]

	return state, ok
}

// Nothing republishes to hide a difference.
func (r *profileTunnelRegistry) validatePublishedLocked() error {
	snapshot := r.published.Load()

	if snapshot == nil {
		if len(r.byProfile) != 0 {
			return errLabUncertain
		}

		return nil
	}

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

func (r *profileTunnelRegistry) validateRegistryLocked() error {
	if err := r.validatePublishedLocked(); err != nil {
		return err
	}

	return validateTunnelMembership(r.byProfile, r.slotLimit())
}

func (r *profileTunnelRegistry) requireRegistryLocked(lab LabInfo) (*profileTunnelState, error) {
	if err := r.validateRegistryLocked(); err != nil {
		return nil, err
	}

	state, exists := r.byProfile[lab.ProfileID]
	if !exists || state.namespace != lab.Namespace || state.doubleHop != (lab.Topology == LabDoubleHop) {
		return nil, errLabUncertain
	}

	return state, nil
}

// nil, nil: lab has no tunnel to clean up.
func (r *profileTunnelRegistry) cleanupStateLocked(lab LabInfo) (*profileTunnelState, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if err := r.validateRegistryLocked(); err != nil {
		return nil, err
	}

	if state, exists := r.byProfile[lab.ProfileID]; exists {
		if state.namespace != lab.Namespace || state.doubleHop != (lab.Topology == LabDoubleHop) {
			return nil, errLabUncertain
		}

		return state, nil
	}

	if lab.State == LabTunnelConfigured {
		return nil, errLabUncertain
	}

	for _, state := range r.byProfile {
		if state.namespace == lab.Namespace {
			return nil, errLabUncertain
		}
	}

	return nil, nil
}

func (r *profileTunnelRegistry) canClaimRegistryLocked() error {
	if err := r.validateRegistryLocked(); err != nil {
		return err
	}

	if len(r.byProfile)+doubleHopCount(r.byProfile) >= r.slotLimit() {
		return errTunnelSlotBusy
	}

	return nil
}

func (r *profileTunnelRegistry) canClaimLabRegistryLocked(lab LabInfo) error {
	if err := r.validateRegistryLocked(); err != nil {
		return err
	}

	if lab.ProfileID == "" || lab.Namespace == "" {
		return errLabInvalid
	}

	if _, exists := r.byProfile[lab.ProfileID]; exists {
		return errTunnelSlotBusy
	}

	for _, state := range r.byProfile {
		if state.namespace == lab.Namespace {
			return errLabUncertain
		}
	}

	slots := 1
	if lab.Topology == LabDoubleHop {
		slots = 2
	}
	if len(r.byProfile)+doubleHopCount(r.byProfile)+slots > r.slotLimit() {
		return errTunnelSlotBusy
	}

	return nil
}

func (r *profileTunnelRegistry) canClaimLabLocked(lab LabInfo) error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.canClaimLabRegistryLocked(lab)
}

func (r *profileTunnelRegistry) canCreateLabLocked() error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if err := r.validateRegistryLocked(); err != nil {
		return err
	}

	if len(r.byProfile)+doubleHopCount(r.byProfile) >= r.slotLimit() {
		return errTunnelSlotBusy
	}

	return nil
}

func (r *profileTunnelRegistry) validateLocked() error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.validateRegistryLocked()
}

func (r *profileTunnelRegistry) requireLocked(lab LabInfo) (*profileTunnelState, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.requireRegistryLocked(lab)
}

func (r *profileTunnelRegistry) canClaimLocked() error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.canClaimRegistryLocked()
}

func (r *profileTunnelRegistry) validatedStatesLocked() ([]*profileTunnelState, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if err := r.validateRegistryLocked(); err != nil {
		return nil, err
	}

	states := make([]*profileTunnelState, 0, len(r.byProfile))
	for _, state := range r.byProfile {
		states = append(states, state)
	}

	return states, nil
}

// knownStatesLocked includes attempts the map and the copy disagree on. Only for containment and
// shutdown, never for authorization or retirement proof.
func (r *profileTunnelRegistry) knownStatesLocked() []*profileTunnelState {
	r.mu.RLock()
	defer r.mu.RUnlock()

	seen := make(map[*profileTunnelState]struct{})

	for _, state := range r.byProfile {
		if state != nil {
			seen[state] = struct{}{}
		}
	}

	if snapshot := r.published.Load(); snapshot != nil {
		for _, state := range snapshot.byProfile {
			if state != nil {
				seen[state] = struct{}{}
			}
		}
	}

	states := make([]*profileTunnelState, 0, len(seen))
	for state := range seen {
		states = append(states, state)
	}

	return states
}

func (r *profileTunnelRegistry) claimLocked(lab LabInfo) (*profileTunnelState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := r.canClaimLabRegistryLocked(lab); err != nil {
		return nil, err
	}

	state := &profileTunnelState{
		tunnelProfile: lab.ProfileID, namespace: lab.Namespace, doubleHop: lab.Topology == LabDoubleHop,
	}

	if r.byProfile == nil {
		r.byProfile = make(map[string]*profileTunnelState)
	}

	r.byProfile[lab.ProfileID] = state
	r.publishLocked()

	return state, nil
}

// Only once the tunnel is gone and its authorization dropped; the generation stays for the proof.
func (r *profileTunnelRegistry) retireLocked(lab LabInfo, state *profileTunnelState) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	registered, err := r.requireRegistryLocked(lab)
	if err != nil || state == nil || registered != state || state.proxyPlane.Load() != nil ||
		state.verifiedEvidence != nil || state.localCandidate != nil || state.preparedLease != nil {
		return errLabUncertain
	}

	delete(r.byProfile, lab.ProfileID)
	r.publishLocked()

	return nil
}
