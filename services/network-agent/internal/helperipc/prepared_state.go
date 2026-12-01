package helperipc

import "errors"

// errPreparedLeaseMismatch: the registry is consistent, but its lease is not that attempt's.
var errPreparedLeaseMismatch = errors.New("prepared lease does not match its tunnel attempt")

// preparedOwnerLocked returns the lab of state's prepared lease p, if p is that registered
// attempt's lease on its own candidate generation. errLabUncertain means the registry itself is
// inconsistent; errPreparedLeaseMismatch only the lease. The caller holds l.mu, exclusive or shared
// with the profile's guard.
func (l *LabLifecycle) preparedOwnerLocked(state *profileTunnelState, p *preparedEgressLease) (LabInfo, error) {
	if state == nil || p == nil || state.preparedLease != p {
		return LabInfo{}, errLabUncertain
	}

	lab, exists := l.labs.get(state.tunnelProfile)
	if !exists || lab.Namespace != state.namespace {
		return LabInfo{}, errLabUncertain
	}

	if registered, err := l.tunnelStates.requireLocked(lab); err != nil || registered != state {
		return LabInfo{}, errLabUncertain
	}

	if p.info.ProfileID != lab.ProfileID || p.info.Namespace != lab.Namespace || state.candidateGeneration == "" ||
		p.info.TunnelGeneration != state.candidateGeneration {
		return LabInfo{}, errPreparedLeaseMismatch
	}

	return lab, nil
}

// refusePreparedOwnerLocked answers preparedOwnerLocked's error. A lease that is not its attempt's
// loses its authorization, and nothing new is created, but the attempt's cleanup and release stay
// open: the registry still names the owner. An inconsistent registry names none, so every lab is
// kept for recovery: phase one of the containment here, the finalization by the last holder of l.mu.
// The caller holds l.mu, exclusive or shared with the profile's guard.
func (l *LabLifecycle) refusePreparedOwnerLocked(state *profileTunnelState, err error) error {
	if errors.Is(err, errPreparedLeaseMismatch) {
		l.blockNewAuthorizationLocked()
		state.invalidateAuthorizationLocked()

		return errLabUncertain
	}

	return l.requestOwnershipContainmentLocked()
}

// containPreparedOwnershipLocked: the registry no longer tells which lab owns the kernel resources,
// so the helper is quarantined, every lab is kept for recovery, and nothing is retired. Only for
// callers holding the exclusive l.mu; a shared one calls requestOwnershipContainmentLocked alone.
func (l *LabLifecycle) containPreparedOwnershipLocked() error {
	err := l.requestOwnershipContainmentLocked()
	l.finalizeOwnershipContainmentLocked()

	return err
}
