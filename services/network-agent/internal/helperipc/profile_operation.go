package helperipc

type profileOperationMode uint8

const (
	profileOperationExclusive profileOperationMode = iota
	profileOperationMetadata
	profileOperationVerify
	profileOperationDataPlane // traffic windows and plane creation
	profileOperationLease     // candidate, preparation and release
	profileOperationProbe     // single-source and multi-source probes
	profileOperationMonitor   // the egress monitor's check; it may enter beside a waiting topology operation
)

// The exclusive mode: create, connect, disconnect and delete. Every other operation is shared.
func (l *LabLifecycle) tryLockProfileOperation(profileID string) (func(), bool) {
	return l.tryLockProfileOperationMode(profileID, profileOperationExclusive)
}

// Lock order: the profile guard, then the topology admission, then l.mu. Never take a guard while
// holding l.mu. While a topology operation waits, nothing new is admitted but a monitor check. The
// last holder to let go finalizes a pending containment; until it is finalized, nothing new starts.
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
	case profileOperationMetadata, profileOperationVerify, profileOperationDataPlane, profileOperationLease,
		profileOperationProbe, profileOperationMonitor:
		var acquired bool
		if mode == profileOperationMonitor {
			acquired = l.topology.tryMonitorReader(&l.mu, profileID)
		} else {
			acquired = l.topology.tryReader(&l.mu)
		}

		if !acquired {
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

		return func() {
			l.mu.RUnlock()
			guard.release()

			l.tryFinalizeOwnershipContainment()
		}, true

	case profileOperationExclusive:

	default:
		guard.release()
		return nil, false
	}

	if !l.topology.tryWriter(&l.mu) {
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
