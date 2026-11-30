package helperipc

import "sync"

// profileOperationLocks admits one operation per profile, whether or not the profile has a tunnel
// attempt yet. mu guards only the map, and is never held across a network or kernel operation.
type profileOperationLocks struct {
	mu   sync.Mutex
	held map[string]*profileOperationGuard
}

// profileOperationGuard is one acquisition; a released guard cannot release a later one.
type profileOperationGuard struct {
	owner     *profileOperationLocks
	profileID string
}

// tryAcquire never waits for another operation of the same profile.
func (r *profileOperationLocks) tryAcquire(profileID string) (*profileOperationGuard, bool) {
	if profileID == "" {
		return nil, false
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.held[profileID]; exists {
		return nil, false
	}

	if r.held == nil {
		r.held = make(map[string]*profileOperationGuard)
	}

	guard := &profileOperationGuard{owner: r, profileID: profileID}
	r.held[profileID] = guard

	return guard, true
}

// release removes exactly this acquisition, and reports whether it was still held.
func (g *profileOperationGuard) release() bool {
	if g == nil || g.owner == nil {
		return false
	}

	r := g.owner

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.held[g.profileID] != g {
		return false
	}

	delete(r.held, g.profileID)

	return true
}
