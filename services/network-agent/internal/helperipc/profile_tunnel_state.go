package helperipc

import "sync/atomic"

// profileTunnelState is one tunnel's state, guarded by LabLifecycle.mu except proxyPlane.
type profileTunnelState struct {
	tunnelProfile string // owner of the one tunnel or unfinished attempt

	verifiedEvidence *verifiedMultiProbeEvidence // the last checked V2 attempt, if still valid
	localCandidate   *localEgressCandidate       // the evidence one reservation consumed; not a lease
	preparedLease    *preparedEgressLease        // that candidate bound to a durable reservation; not active

	candidateGeneration string // the tracked tunnel's candidate-bearing generation

	// The backend once named another generation for it: no later cleanup proves its retirement.
	candidateGenerationContradicted bool

	// Set under mu; the keeper clears it without mu when it exits.
	proxyPlane atomic.Pointer[proxyPlane]
}
