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

// verificationError: a verification is diagnostic, not a new authorization, so a creation block
// alone does not stop it (a sealed lab after a confirmed release, for one); a quarantine does.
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

// commitAuthorization publishes an authorization only while safety still allows it: a successful
// backend check does not. commit runs under safety.mu's read lock, so it does only bounded
// in-memory work, and never calls a backend, takes l.mu or reads safety again.
func (s *lifecycleSafety) commitAuthorization(commit func() error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := s.authorizationErrorLocked(); err != nil {
		return err
	}

	return commit()
}
