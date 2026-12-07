package helperipc

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

var errEvidenceUnavailable = errors.New("no matching fresh verified egress evidence")

// CandidateInfo is a local receipt, neither a global reservation nor a lease; it permits no traffic.
// ExpiresAt is wall-clock metadata; the helper keeps the monotonic deadline.
type CandidateInfo struct {
	MultiProbeTargetInfo

	EvidenceNonce    string `json:"evidence_nonce"`    // the consumed probe attempt
	ReservationNonce string `json:"reservation_nonce"` // the candidate capability

	IPv4       netip.Addr `json:"ipv4"`
	ObservedAt time.Time  `json:"observed_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
}

// A reservation never makes the evidence younger: the candidate keeps its monotonic deadline.
type localEgressCandidate struct {
	info     CandidateInfo
	evidence verifiedEgressEvidence
}

func (c *localEgressCandidate) fresh(now time.Time) bool {
	return c != nil && c.evidence.fresh(now)
}

func (c *CandidateInfo) valid() bool {
	return c != nil &&
		c.MultiProbeTargetInfo.valid() &&
		validCandidatePolicy(c.Topology, c.Policy) &&
		helperauth.ValidPublicProbeIPv4(c.IPv4) &&
		helperauth.ValidCapabilityNonce(c.EvidenceNonce) &&
		helperauth.ValidCapabilityNonce(c.ReservationNonce) &&
		c.EvidenceNonce != c.ReservationNonce &&
		c.ObservedAt.Unix() > 0 &&
		c.ExpiresAt.After(c.ObservedAt) &&
		c.ExpiresAt.Sub(c.ObservedAt) <= verifiedProbeEvidenceTTL
}

// candidateExpiry: the evidence's deadline holds on the monotonic clock, but read on the wall clock a
// step back of up to a second may put it past the observation's TTL, which a receipt may never claim.
func candidateExpiry(observedAt, expiresAt time.Time) time.Time {
	if limit := observedAt.Add(verifiedProbeEvidenceTTL); expiresAt.After(limit) {
		return limit
	}

	return expiresAt
}

func validCandidateIntent(intent *helperauth.Intent) bool {
	if intent == nil {
		return false
	}

	expected, err := newCandidateIntent(intent.Operation, intent.ProfileID, intent.Namespace, intent.ProbeIPv4,
		intent.TunnelGeneration, intent.EvidenceNonce)

	return err == nil && *intent == expected
}

// The address comes from the evidence, never from the request.
func candidateIntentFromEvidence(e *verifiedEgressEvidence) (helperauth.Intent, error) {
	if e == nil || !helperauth.ValidPublicProbeIPv4(e.ipv4) {
		return helperauth.Intent{}, errEvidenceUnavailable
	}

	return newCandidateIntent(candidateOperation(e.intent.Operation), e.intent.ProfileID, e.intent.Namespace,
		e.intent.ProbeIPv4, e.intent.TunnelGeneration, e.nonce)
}

// Structural only: the helper verified the signature.
func (c *CandidateInfo) matchesCapability(intent *helperauth.Intent, capability *helperauth.SignedCapability) bool {
	if !c.valid() || !validCandidateIntent(intent) || capability == nil {
		return false
	}

	expected, err := newCandidateIntent(candidateOperation(c.Policy), c.ProfileID, c.Namespace, c.IdentIPv4,
		c.TunnelGeneration, c.EvidenceNonce)

	claims := capability.Claims

	return err == nil &&
		*intent == expected &&
		claims.Intent == expected &&
		claims.Version == helperauth.Version &&
		claims.HelperID == c.HelperID &&
		claims.Nonce == c.ReservationNonce
}

// reserveEgressCandidate opens no firewall, activates no lease and reserves nothing across runtimes.
// Refusals before the capability is accepted leave the evidence untouched; once accepted, it is
// gone for good, and a failed verification faults the lab and removes the tunnel.
func (l *LabLifecycle) reserveEgressCandidate(
	ctx context.Context,
	req Request,
	v *helperauth.Verifier,
	runtimeID string,
) (CandidateInfo, error) {
	if req.Version != Version || !validCandidateIntent(req.Intent) || req.Operation != req.Intent.Operation ||
		len(req.Config) != 0 {
		return CandidateInfo{}, errLabInvalid
	}

	if l == nil || l.backend == nil || l.generationProbes == nil || l.multiProbes == nil {
		return CandidateInfo{}, errLabUnavailable
	}

	if v == nil || req.Capability == nil {
		return CandidateInfo{}, errLabAuthorization
	}

	releaseOperation, acquired := l.tryLockProfileOperationMode(req.Intent.ProfileID, profileOperationLease)
	if !acquired {
		return CandidateInfo{}, errLabBusy
	}
	defer releaseOperation()

	if l.safety.isClosed() || ctx.Err() != nil {
		return CandidateInfo{}, errLabUnavailable
	}

	if l.safety.creationBlocked() {
		return CandidateInfo{}, errLabUncertain
	}

	requested := *req.Intent

	lab, exists := l.labs.get(requested.ProfileID)
	if !exists {
		return CandidateInfo{}, errLabNotFound
	}

	if lab.Namespace != requested.Namespace {
		return CandidateInfo{}, errLabOwnership
	}
	probePolicy := helperauth.OpPermitMultiProbeV2
	if requested.Operation == helperauth.OpReserveRouteEgressCandidate {
		probePolicy = helperauth.OpPermitRouteProbe
	}
	if !validCandidatePolicy(lab.Topology, probePolicy) {
		return CandidateInfo{}, errLabInvalid
	}

	switch lab.State {
	case LabTunnelConfigured:
	case LabSealed:
		return CandidateInfo{}, errLabInvalid
	default:
		return CandidateInfo{}, errLabFaulted
	}

	state, err := l.tunnelStates.requireLocked(lab)
	if err != nil || l.tunnels == nil {
		return CandidateInfo{}, errLabUncertain
	}

	if state.preparedLease != nil {
		return CandidateInfo{}, errLabBusy
	}

	evidence, err := l.candidateEvidenceLocked(lab, state, requested.Operation, time.Now())
	if err != nil {
		return CandidateInfo{}, err
	}

	expected, err := candidateIntentFromEvidence(evidence)
	if err != nil {
		return CandidateInfo{}, errEvidenceUnavailable
	}

	if requested != expected {
		return CandidateInfo{}, errLabAuthorization
	}

	policy, err := l.multiProbePolicyLocked(v, runtimeID)
	if err != nil {
		return CandidateInfo{}, err
	}

	if requested.Operation == helperauth.OpReserveRouteEgressCandidate {
		policy.Policy = helperauth.OpPermitRouteProbe
	}
	if !validCandidatePolicy(lab.Topology, policy.Policy) || policy.Policy != evidence.intent.Operation ||
		policy.HelperID != evidence.helperID ||
		policy.IdentIPv4 != expected.ProbeIPv4 {
		return CandidateInfo{}, errLabUncertain
	}

	generation, err := l.currentGenerationLocked(ctx, lab)
	if err != nil {
		return CandidateInfo{}, errLabUncertain
	}

	if generation != expected.TunnelGeneration {
		return CandidateInfo{}, errLabAuthorization
	}

	// A reservation is its own signed attempt, never the probe's capability again.
	if req.Capability.Claims.Nonce == evidence.nonce {
		return CandidateInfo{}, errLabAuthorization
	}

	if err := l.canTrackCandidateLocked(state, generation, req.Capability.Claims.Nonce); err != nil {
		return CandidateInfo{}, err
	}

	if ctx.Err() != nil {
		return CandidateInfo{}, errLabUnavailable
	}

	if !evidence.fresh(time.Now()) {
		return CandidateInfo{}, errEvidenceUnavailable
	}

	if err := l.safety.commitAuthorization(func() error {
		if err := v.VerifyAndConsume(*req.Capability, expected); err != nil {
			return fmt.Errorf("%w: %w", errLabAuthorization, err)
		}

		return nil
	}); err != nil {
		return CandidateInfo{}, err
	}

	// The consumption point: from here, no failure or timeout restores the evidence.
	state.clearProbeEvidenceLocked()
	state.localCandidate = nil

	verifyCtx, cancel := context.WithDeadline(ctx, evidence.expiresAt)
	defer cancel()

	// Expired before any kernel work: the tunnel is left as it is, not faulted for a timing reason. A
	// deadline passing during the verification below does fault the lab.
	if verifyCtx.Err() != nil || !evidence.fresh(time.Now()) {
		return CandidateInfo{}, errEvidenceUnavailable
	}

	if _, err := l.verifyTunnelLocked(verifyCtx, lab); err != nil {
		return CandidateInfo{}, err
	}

	if err := l.safety.authorizationError(); err != nil {
		return CandidateInfo{}, err
	}

	current, err := l.currentGenerationLocked(ctx, lab)
	if err == nil && current != generation {
		err = errors.New("tunnel generation changed during the reservation")
	}

	if err != nil {
		faulted := lab
		faulted.State = LabFaulted
		l.labs.set(lab.ProfileID, faulted)

		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), tunnelCleanupTimeout)
		defer cleanupCancel()

		return CandidateInfo{}, errors.Join(errLabUncertain, err, l.clearTunnelLocked(cleanupCtx, faulted))
	}

	if !evidence.fresh(time.Now()) {
		return CandidateInfo{}, errEvidenceUnavailable
	}

	if verifyCtx.Err() != nil {
		return CandidateInfo{}, errLabUnavailable
	}

	result := CandidateInfo{
		MultiProbeTargetInfo: MultiProbeTargetInfo{
			ProfileID:            lab.ProfileID,
			Namespace:            lab.Namespace,
			TunnelGeneration:     current,
			Topology:             lab.Topology,
			MultiProbePolicyInfo: policy,
		},
		EvidenceNonce:    evidence.nonce,
		ReservationNonce: req.Capability.Claims.Nonce,
		IPv4:             evidence.ipv4,
		ObservedAt:       evidence.observedAt.UTC(),
		ExpiresAt:        candidateExpiry(evidence.observedAt.UTC(), evidence.expiresAt.UTC()),
	}

	if !result.matchesCapability(&expected, req.Capability) {
		return CandidateInfo{}, errLabUncertain
	}

	err = l.safety.commitAuthorization(func() error {
		if !evidence.fresh(time.Now()) || verifyCtx.Err() != nil {
			return errEvidenceUnavailable
		}

		// Every published candidate has its retirement record.
		if err := l.rememberCandidateLocked(result); err != nil {
			return err
		}

		state.localCandidate = &localEgressCandidate{info: result, evidence: *evidence}

		return nil
	})
	if err != nil {
		return CandidateInfo{}, err
	}

	return result, nil
}

func validCandidateResponse(req Request, resp Response, receivedAt time.Time) bool {
	if !isCandidateOperation(req.Operation) || !resp.OK {
		return resp.Candidate == nil
	}

	return !resp.NetworkReady &&
		req.Intent != nil && req.Operation == req.Intent.Operation &&
		resp.Candidate.matchesCapability(req.Intent, req.Capability) &&
		!receivedAt.Before(resp.Candidate.ObservedAt) &&
		receivedAt.Before(resp.Candidate.ExpiresAt)
}

// ReserveEgressCandidate takes no address: only the helper's evidence names one.
func ReserveEgressCandidate(
	ctx context.Context,
	socketPath, profileID, namespace string,
	capability helperauth.SignedCapability,
) (Response, error) {
	return reserveCandidate(ctx, socketPath, profileID, namespace, helperauth.OpReserveEgressCandidate, capability)
}

func reserveCandidate(ctx context.Context, socketPath, profileID, namespace, operation string,
	capability helperauth.SignedCapability,
) (Response, error) {
	signed := capability.Claims.Intent

	intent, err := newCandidateIntent(operation, profileID, namespace, signed.ProbeIPv4,
		signed.TunnelGeneration, signed.EvidenceNonce)
	if err != nil || signed != intent {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid egress candidate capability"}
	}

	return callRequest(ctx, socketPath, Request{
		Version:    Version,
		Operation:  intent.Operation,
		Intent:     &intent,
		Capability: &capability,
	})
}
