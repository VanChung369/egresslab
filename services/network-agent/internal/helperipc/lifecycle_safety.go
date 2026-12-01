package helperipc

import "sync"

// Every transition is one-way for the helper's lifetime. mu is never held across other work.
type lifecycleSafety struct {
	mu sync.RWMutex

	closed    bool
	blocked   bool
	contained map[string]bool

	// The registry's ownership could not be verified: the whole helper is quarantined until a
	// restart. Sticky; containmentPending clears once the exclusive finalization ran.
	ownershipLost      bool
	containmentPending bool

	// Running traffic windows, cancelled by a shutdown or a containment.
	activeWindows map[*activeTrafficWindow]struct{}
}

func (s *lifecycleSafety) isClosed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.closed
}

func (s *lifecycleSafety) creationBlocked() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.blocked
}

func (s *lifecycleSafety) allowsAuthorization() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return !s.closed && !s.blocked
}

func (s *lifecycleSafety) beginShutdown() {
	s.mu.Lock()

	s.closed = true

	windows := s.activeWindows
	s.activeWindows = nil

	s.mu.Unlock()

	cancelTrafficWindows(windows)
}

// blockNewCreation is helper-wide: it also cancels every running traffic window.
func (s *lifecycleSafety) blockNewCreation() {
	s.mu.Lock()

	s.blocked = true

	windows := s.activeWindows
	s.activeWindows = nil

	s.mu.Unlock()

	cancelTrafficWindows(windows)
}

// A contained profile's namespace is never cleaned up.
func (s *lifecycleSafety) containProfiles(profileIDs ...string) {
	s.mu.Lock()

	s.blocked = true

	if s.contained == nil {
		s.contained = make(map[string]bool)
	}

	for _, profileID := range profileIDs {
		s.contained[profileID] = true
	}

	windows := s.activeWindows
	s.activeWindows = nil

	s.mu.Unlock()

	cancelTrafficWindows(windows)
}

func (s *lifecycleSafety) isContained(profileID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.ownershipLost || s.contained[profileID]
}

func (s *lifecycleSafety) beginOwnershipContainment() {
	s.mu.Lock()

	if s.ownershipLost {
		s.mu.Unlock()
		return
	}

	s.blocked = true
	s.ownershipLost = true
	s.containmentPending = true

	windows := s.activeWindows
	s.activeWindows = nil

	s.mu.Unlock()

	cancelTrafficWindows(windows)
}

func (s *lifecycleSafety) hasLostOwnership() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.ownershipLost
}

func (s *lifecycleSafety) hasPendingContainment() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.containmentPending
}

func (s *lifecycleSafety) finishOwnershipContainment() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.containmentPending = false
}
