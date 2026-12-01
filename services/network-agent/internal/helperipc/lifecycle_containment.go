package helperipc

// requestOwnershipContainmentLocked is phase one: under l.mu, shared or exclusive, it stops every new
// authorization and closes every plane, by their own synchronization. It changes no profile's
// mutable lease state.
func (l *LabLifecycle) requestOwnershipContainmentLocked() error {
	l.safety.beginOwnershipContainment()

	for _, state := range l.tunnelStates.knownStatesLocked() {
		if plane := state.proxyPlane.Load(); plane != nil {
			plane.close(errLabAuthorization)
		}
	}

	return errLabUncertain
}

// blockNewAuthorizationLocked blocks every new authorization helper-wide, cancels every running window
// and closes every plane. It drops no other profile's lease and proves no retirement. For helper-wide
// incidents only; one profile's VPN failure stays that profile's. The caller holds l.mu, shared or
// exclusive.
func (l *LabLifecycle) blockNewAuthorizationLocked() {
	l.safety.blockNewCreation()

	for _, state := range l.tunnelStates.knownStatesLocked() {
		if plane := state.proxyPlane.Load(); plane != nil {
			plane.close(errLabAuthorization)
		}
	}
}

// finalizeOwnershipContainmentLocked is phase two, under the exclusive l.mu: every evidence,
// candidate and lease is dropped and every lab faulted. Resources and reservations stay for recovery.
func (l *LabLifecycle) finalizeOwnershipContainmentLocked() {
	if !l.safety.hasPendingContainment() {
		return
	}

	l.invalidateAllAuthorizationLocked()

	for _, lab := range l.labs.list() {
		lab.State = LabFaulted
		l.labs.set(lab.ProfileID, lab)
	}

	l.safety.finishOwnershipContainment()
}

// tryFinalizeOwnershipContainment never waits and never upgrades a read lock. The caller holds
// neither l.mu nor a profile guard.
func (l *LabLifecycle) tryFinalizeOwnershipContainment() {
	if !l.safety.hasPendingContainment() {
		return
	}

	if !l.mu.TryLock() {
		return
	}
	defer l.mu.Unlock()

	l.finalizeOwnershipContainmentLocked()
}

func (l *LabLifecycle) unlockSharedCoordinator() {
	l.mu.RUnlock()
	l.tryFinalizeOwnershipContainment()
}

func (l *LabLifecycle) unlockExclusiveCoordinator() {
	l.finalizeOwnershipContainmentLocked()
	l.mu.Unlock()
	l.tryFinalizeOwnershipContainment()
}
