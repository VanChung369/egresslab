package helperipc

type profileOperationMode uint8

const (
	profileOperationExclusive profileOperationMode = iota
	profileOperationMetadata
	profileOperationVerify
	profileOperationDataPlane // traffic windows and plane creation
	profileOperationLease     // monitor, candidate, preparation and release
)

// Operations stay exclusive until their containment and admission paths are migrated.
func (l *LabLifecycle) tryLockProfileOperation(profileID string) (func(), bool) {
	return l.tryLockProfileOperationMode(profileID, profileOperationExclusive)
}

// Lock order: the profile guard, then l.mu. Never take a guard while holding l.mu. The last holder
// to let go finalizes a pending containment; until it is finalized, nothing new starts.
func (l *LabLifecycle) tryLockProfileOperationMode(profileID string, mode profileOperationMode) (func(), bool) {
	if l.safety.hasPendingContainment() {
		l.tryFinalizeOwnershipContainment()

		if l.safety.hasPendingContainment() {
			return nil, false
		}
	}

	guard, ok := l.profileOps.tryAcquire(profileID)
	if !ok {
		return nil, false
	}

	switch mode {
	case profileOperationMetadata, profileOperationVerify, profileOperationDataPlane, profileOperationLease:
		if !l.mu.TryRLock() {
			guard.release()
			return nil, false
		}

		// A containment may have begun after the check above.
		if l.safety.hasPendingContainment() {
			l.mu.RUnlock()
			guard.release()

			l.tryFinalizeOwnershipContainment()

			return nil, false
		}

		shared := mode != profileOperationVerify

		if mode == profileOperationVerify {
			// A configured tunnel's verification can fault, clean up and contain: exclusive.
			lab, exists := l.labs.get(profileID)
			shared = !exists || lab.State != LabTunnelConfigured
		}

		if shared {
			return func() {
				l.mu.RUnlock()
				guard.release()

				l.tryFinalizeOwnershipContainment()
			}, true
		}

		// A read lock is never upgraded: only the guard is kept across.
		l.mu.RUnlock()

	case profileOperationExclusive:

	default:
		guard.release()
		return nil, false
	}

	if !l.mu.TryLock() {
		guard.release()
		l.tryFinalizeOwnershipContainment()

		return nil, false
	}

	return func() {
		l.finalizeOwnershipContainmentLocked()

		l.mu.Unlock()
		guard.release()

		l.tryFinalizeOwnershipContainment()
	}, true
}
