package helperipc

import (
	"context"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func isCandidateOperation(operation string) bool {
	return operation == helperauth.OpReserveEgressCandidate || operation == helperauth.OpReserveRouteEgressCandidate
}

func candidateOperation(policy string) string {
	switch policy {
	case helperauth.OpPermitMultiProbeV2:
		return helperauth.OpReserveEgressCandidate
	case helperauth.OpPermitRouteProbe:
		return helperauth.OpReserveRouteEgressCandidate
	default:
		return ""
	}
}

func newCandidateIntent(operation, profileID, namespace, pin, generation, nonce string) (helperauth.Intent, error) {
	switch operation {
	case helperauth.OpReserveEgressCandidate:
		return helperauth.NewReserveEgressCandidateIntent(profileID, namespace, pin, generation, nonce)
	case helperauth.OpReserveRouteEgressCandidate:
		return helperauth.NewReserveRouteEgressCandidateIntent(profileID, namespace, pin, generation, nonce)
	default:
		return helperauth.Intent{}, errEvidenceUnavailable
	}
}

func (l *LabLifecycle) candidateEvidenceLocked(lab LabInfo, state *profileTunnelState, operation string,
	now time.Time,
) (*verifiedEgressEvidence, error) {
	if state == nil {
		return nil, errLabUncertain
	}
	switch operation {
	case helperauth.OpReserveEgressCandidate:
		if lab.Topology != "" || state.doubleHop {
			return nil, errLabInvalid
		}
		e := state.verifiedEvidence
		if !e.fresh(now) || e.intent.Operation != helperauth.OpPermitMultiProbeV2 {
			return nil, errEvidenceUnavailable
		}
		return e, nil
	case helperauth.OpReserveRouteEgressCandidate:
		if !l.routeProbeOperationEnabled() {
			return nil, errLabUnavailable
		}
		if lab.Topology != LabDoubleHop || !state.doubleHop {
			return nil, errLabInvalid
		}
		return state.verifiedRouteEvidence.candidateEvidence(now)
	default:
		return nil, errLabInvalid
	}
}

// ReserveRouteEgressCandidate consumes one combined attempt on the helper.
func ReserveRouteEgressCandidate(ctx context.Context, socketPath, profileID, namespace string,
	capability helperauth.SignedCapability,
) (Response, error) {
	return reserveCandidate(ctx, socketPath, profileID, namespace, helperauth.OpReserveRouteEgressCandidate, capability)
}
