package helperipc

import "sync"

// mu guards only the map and is never held across kernel or network work.
type profileOperationLocks struct {
	mu   sync.Mutex
	held map[string]*profileOperationGuard
}

// A released guard cannot release a later acquisition of the same profile.
type profileOperationGuard struct {
	owner     *profileOperationLocks
	profileID string
}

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
