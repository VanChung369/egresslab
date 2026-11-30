package helperipc

// tryLockProfileOperation takes the profile's operation guard, then the lifecycle mutex, without
// waiting for either. Until shared state and the backend have their own locks, the order is always
// the guard first; a function that holds l.mu never takes a guard. The release must run exactly once.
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
