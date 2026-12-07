package helperipc

import (
	"errors"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// errPreparedLeaseMismatch: the registry is consistent, but its lease is not that attempt's.
var errPreparedLeaseMismatch = errors.New("prepared lease does not match its tunnel attempt")

// errLabUncertain means the registry itself is inconsistent; errPreparedLeaseMismatch only the
// lease. The caller holds l.mu, exclusive or shared with the profile's guard.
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
		p.info.TunnelGeneration != state.candidateGeneration || p.info.Topology != lab.Topology ||
		state.doubleHop != (lab.Topology == LabDoubleHop) || !validCandidatePolicy(lab.Topology, p.info.Policy) {
		return LabInfo{}, errPreparedLeaseMismatch
	}
	if state.doubleHop && (!l.routeMonitorEnabled() || p.evidence.intent.Operation != helperauth.OpPermitRouteProbe ||
		p.evidence.ipv4 != p.info.IPv4 || p.evidence.intent.TunnelGeneration != p.info.TunnelGeneration) {
		return LabInfo{}, errPreparedLeaseMismatch
	}

	return lab, nil
}

// A lease that is not its attempt's loses its authorization and nothing new is created, but its
// cleanup and release stay open: the registry still names the owner. An inconsistent registry names
// none, so every lab is kept for recovery. The caller holds l.mu, exclusive or shared with the
// profile's guard.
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
