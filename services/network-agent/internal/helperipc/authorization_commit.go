package helperipc

// The caller holds safety.mu.
func (s *lifecycleSafety) authorizationErrorLocked() error {
	if s.closed {
		return errLabUnavailable
	}

	if s.blocked || s.ownershipLost {
		return errLabUncertain
	}

	return nil
}

func (s *lifecycleSafety) authorizationError() error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.authorizationErrorLocked()
}

// A verification is diagnostic, not a new authorization: a creation block alone does not stop it,
// a quarantine does.
func (s *lifecycleSafety) verificationError(profileID string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.closed {
		return errLabUnavailable
	}

	if s.ownershipLost || s.contained[profileID] {
		return errLabUncertain
	}

	return nil
}

// commit runs under safety.mu's read lock: only bounded in-memory work, never a backend call, l.mu
// or another read of safety.
func (s *lifecycleSafety) commitAuthorization(commit func() error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.authorizationErrorLocked(); err != nil {
		return err
	}

	return commit()
}
