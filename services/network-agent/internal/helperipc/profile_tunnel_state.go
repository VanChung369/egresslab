package helperipc

import "sync/atomic"

// profileTunnelState is one tunnel attempt's state. Each attempt gets a new one; it is never reused
// or copied.
type profileTunnelState struct {
	// Immutable after registration: read without LabLifecycle.mu.
	tunnelProfile string
	namespace     string

	// The rest is guarded by the exclusive lifecycle coordinator, or by the shared one with the owning
	// profile's guard. proxyPlane uses atomic publication and its own synchronization.

	verifiedEvidence *verifiedMultiProbeEvidence // the last checked V2 attempt, if still valid
	localCandidate   *localEgressCandidate       // the evidence one reservation consumed; not a lease
	preparedLease    *preparedEgressLease        // that candidate bound to a durable reservation; not active

	candidateGeneration string // the tracked tunnel's candidate-bearing generation

	// The backend once named another generation for it: no later cleanup proves its retirement. Also
	// set under l.mu's read lock with the profile's guard.
	candidateGenerationContradicted bool

	// Set under mu; the keeper clears it without mu when it exits.
	proxyPlane atomic.Pointer[proxyPlane]
}

// invalidateAuthorizationLocked drops this attempt's streams, evidence, candidate and lease. It
// retires no generation and keeps the candidate generation. The caller holds LabLifecycle.mu,
// exclusive or shared with this state's profile guard.
func (s *profileTunnelState) invalidateAuthorizationLocked() {
	if s == nil {
		return
	}

	if plane := s.proxyPlane.Swap(nil); plane != nil {
		plane.close(errLabAuthorization)
	}

	s.verifiedEvidence = nil
	s.localCandidate = nil
	s.preparedLease = nil
}
