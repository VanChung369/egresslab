package helperipc

import "sync/atomic"

// Each tunnel attempt gets a new profileTunnelState; it is never reused or copied.
type profileTunnelState struct {
	// Immutable after registration: read without LabLifecycle.mu.
	tunnelProfile string
	namespace     string
	doubleHop     bool

	// The rest is guarded by the exclusive lifecycle coordinator, or by the shared one with the owning
	// profile's guard. proxyPlane uses atomic publication and its own synchronization.

	verifiedEvidence      *verifiedMultiProbeEvidence // the last checked V2 attempt, if still valid
	verifiedRouteEvidence *verifiedRouteEvidence      // the last checked combined attempt
	localCandidate        *localEgressCandidate       // the evidence one reservation consumed; not a lease
	preparedLease         *preparedEgressLease        // that candidate bound to a durable reservation; not active

	candidateGeneration string // the tracked tunnel's candidate-bearing generation

	// The backend once named another generation for it: no later cleanup proves its retirement. Also
	// set under l.mu's read lock with the profile's guard.
	candidateGenerationContradicted bool

	// Set under mu; the keeper clears it without mu when it exits.
	proxyPlane atomic.Pointer[proxyPlane]
}

// invalidateAuthorizationLocked retires no generation and keeps the candidate generation. The caller
// holds LabLifecycle.mu, exclusive or shared with this state's profile guard.
func (s *profileTunnelState) invalidateAuthorizationLocked() {
	if s == nil {
		return
	}

	// Closed before it is unpublished, as its keeper does: a block that still finds it waits for the
	// close. The profile's guard, or the exclusive lock, keeps a new plane from being published meanwhile.
	if plane := s.proxyPlane.Load(); plane != nil {
		plane.close(errLabAuthorization)
		s.proxyPlane.CompareAndSwap(plane, nil)
	}

	s.clearProbeEvidenceLocked()
	s.localCandidate = nil
	s.preparedLease = nil
}

func (s *profileTunnelState) clearProbeEvidenceLocked() {
	s.verifiedEvidence = nil
	s.verifiedRouteEvidence = nil
}
