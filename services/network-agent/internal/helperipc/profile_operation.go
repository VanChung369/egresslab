package helperipc

// Lock order: the profile guard, then l.mu. Never take a guard while holding l.mu.
func (l *LabLifecycle) tryLockProfileOperation(profileID string) (func(), bool) {
	guard, ok := l.profileOps.tryAcquire(profileID)
	if !ok {
		return nil, false
	}

	if !l.mu.TryLock() {
		guard.release()

		return nil, false
	}

	return func() {
		l.mu.Unlock()
		guard.release()
	}, true
}
