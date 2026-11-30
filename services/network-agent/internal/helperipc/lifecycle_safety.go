package helperipc

import "sync"

// Every transition is one-way for the helper's lifetime. mu is never held across other work.
type lifecycleSafety struct {
	mu sync.RWMutex

	closed    bool
	blocked   bool
	contained map[string]bool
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
	defer s.mu.Unlock()

	s.closed = true
}

func (s *lifecycleSafety) blockNewCreation() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.blocked = true
}

// A contained profile's namespace is never cleaned up.
func (s *lifecycleSafety) containProfiles(profileIDs ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.blocked = true

	if s.contained == nil {
		s.contained = make(map[string]bool)
	}

	for _, profileID := range profileIDs {
		s.contained[profileID] = true
	}
}

func (s *lifecycleSafety) isContained(profileID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.contained[profileID]
}
