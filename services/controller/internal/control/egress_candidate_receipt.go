package control

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/netip"
	"time"
)

const (
	LabReserveEgressCandidateOp      = "ReserveEgressCandidateV1"
	LabReserveRouteEgressCandidateOp = "ReserveRouteEgressCandidateV1"
)

var (
	ErrReservationCandidateInvalid = errors.New("invalid egress candidate admission")
	ErrReservationCandidateExpired = errors.New("egress candidate freshness expired")
)

// LabCandidateInfo is the helper's CandidateInfo on the wire: a local candidate, not a
// reservation. Valid checks its structure only.
type LabCandidateInfo struct {
	LabMultiProbeTarget

	EvidenceNonce    string `json:"evidence_nonce"`
	ReservationNonce string `json:"reservation_nonce"`

	IPv4       netip.Addr `json:"ipv4"`
	ObservedAt time.Time  `json:"observed_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
}

func (c LabCandidateInfo) Valid() bool {
	return c.LabMultiProbeTarget.Valid() &&
		validLabCandidatePolicy(c.Topology, c.Policy) &&
		validLabPublicIPv4(c.IPv4) &&
		labProbeNoncePattern.MatchString(c.EvidenceNonce) &&
		labProbeNoncePattern.MatchString(c.ReservationNonce) &&
		c.EvidenceNonce != c.ReservationNonce &&
		c.ObservedAt.Unix() > 0 &&
		c.ExpiresAt.After(c.ObservedAt) &&
		c.ExpiresAt.Sub(c.ObservedAt) <= labGenerationProbeFreshness
}

func validLabCandidatePolicy(topology, policy string) bool {
	return topology == "" && policy == LabMultiProbeV2Op ||
		topology == TopologyDoubleHop && policy == LabRouteProbeOp
}

// NewLabReserveEgressCandidateIntent must stay identical to the helper's
// helperauth.NewReserveEgressCandidateIntent; the golden vector pins the signed bytes.
func NewLabReserveEgressCandidateIntent(profileID, namespace, identPin, generation, evidenceNonce string) (LabIntent, error) {
	return newLabCandidateIntent(LabMultiProbeV2Op, profileID, namespace, identPin, generation, evidenceNonce)
}

// NewLabReserveRouteEgressCandidateIntent must match the helper's route candidate intent.
func NewLabReserveRouteEgressCandidateIntent(profileID, namespace, identPin, generation, evidenceNonce string) (LabIntent, error) {
	return newLabCandidateIntent(LabRouteProbeOp, profileID, namespace, identPin, generation, evidenceNonce)
}

func newLabCandidateIntent(policy, profileID, namespace, identPin, generation, evidenceNonce string) (LabIntent, error) {
	if !ValidProfileID(profileID) || !ValidLabNamespace(namespace) || !ValidLabMultiProbePin(identPin) ||
		!ValidLabTunnelGeneration(generation) || !labProbeNoncePattern.MatchString(evidenceNonce) {
		return LabIntent{}, ErrReservationCandidateInvalid
	}

	var operation string
	switch policy {
	case LabMultiProbeV2Op:
		operation = LabReserveEgressCandidateOp
	case LabRouteProbeOp:
		operation = LabReserveRouteEgressCandidateOp
	default:
		return LabIntent{}, ErrReservationCandidateInvalid
	}
	return LabIntent{
		Operation:        operation,
		ProfileID:        profileID,
		Namespace:        namespace,
		ProbeIPv4:        identPin,
		TunnelGeneration: generation,
		EvidenceNonce:    evidenceNonce,
	}, nil
}

// MatchesCapability binds the receipt to the reservation request structurally; the helper checked
// the signature.
func (c LabCandidateInfo) MatchesCapability(capability LabCapability) bool {
	if !c.Valid() {
		return false
	}

	expected, err := newLabCandidateIntent(c.Policy, c.ProfileID, c.Namespace, c.IdentIPv4, c.TunnelGeneration,
		c.EvidenceNonce)
	claims := capability.Claims

	return err == nil &&
		claims.Version == 1 &&
		claims.Intent == expected &&
		claims.HelperID == c.HelperID &&
		claims.Nonce == c.ReservationNonce
}

// candidateAdmission must never be built from an HTTP request body or a user-supplied receipt: the
// receipt carries no helper signature, so only the transport it arrived on vouches for it. Its
// timestamps come from time.Now (monotonic), never reloaded from storage.
type candidateAdmission struct {
	profile RoutingProfile
	binding RuntimeBinding
	runtime TrustedRuntime
	helper  LabHelperInfo
	lab     LabInfo

	publicKey ed25519.PublicKey

	target  LabMultiProbeTarget
	rebuild *routeRebuildConstraint

	probe           LabMultiProbeInfo
	routeProbe      *LabRouteProbeInfo
	probeCapability LabCapability
	probeSentAt     time.Time
	probeReceivedAt time.Time

	receipt           LabCandidateInfo
	reserveCapability LabCapability
	reserveSentAt     time.Time
	reserveReceivedAt time.Time
}

type admittedCandidate struct {
	owner         LeaseOwner
	receipt       LabCandidateInfo
	eligibleUntil time.Time
}

// verifyIssuedLabCapability does not prove that the helper consumed the capability.
func verifyIssuedLabCapability(public ed25519.PublicKey, capability LabCapability) bool {
	if len(public) != ed25519.PublicKeySize {
		return false
	}

	signature, err := base64.RawURLEncoding.DecodeString(capability.Signature)
	if err != nil || len(signature) != ed25519.SignatureSize ||
		base64.RawURLEncoding.EncodeToString(signature) != capability.Signature {
		return false
	}

	raw, err := json.Marshal(capability.Claims)
	if err != nil {
		return false
	}

	return ed25519.Verify(public, append([]byte(labCapabilityDomain), raw...), signature)
}

// stableReservationClock requires to after from, with wall-clock progress within 1 s of monotonic
// progress (when both carry a monotonic reading).
func stableReservationClock(from, to time.Time) bool {
	if from.Unix() <= 0 || to.Unix() <= 0 {
		return false
	}

	elapsed := to.Sub(from)
	step := to.Round(0).Sub(from.Round(0)) - elapsed

	return elapsed >= 0 && step >= -time.Second && step <= time.Second
}

// eligibleAt checks the monotonic deadline fixed at admission and, on the wall clock, that deadline
// and the helper's cutoff again, so a wall-clock step after admission can neither carry eligibility
// past the cutoff nor produce a record whose stored times are out of order.
func eligibleAt(eligibleUntil, candidateExpiresAt, at time.Time) bool {
	wall := at.Round(0)

	return at.Before(eligibleUntil) && wall.Before(eligibleUntil.Round(0)) &&
		wall.Before(candidateExpiresAt.Add(-labProbeClockSkew))
}

func (a candidateAdmission) validateProbeEvidence() (netip.Addr, time.Time, string, error) {
	target := a.target
	claims := a.probeCapability.Claims
	invalid := ErrReservationCandidateInvalid
	if !validLabCandidatePolicy(target.Topology, target.Policy) || !target.Matches(a.helper, a.binding) ||
		claims.HelperID != a.helper.HelperID {
		return netip.Addr{}, time.Time{}, "", invalid
	}
	if a.profile.SingleHop() {
		expected, err := NewLabGenerationProbeIntent(target.ProfileID, target.Namespace, target.IdentIPv4, target.TunnelGeneration)
		if err != nil || claims.Intent != expected || target.Topology != "" || a.routeProbe != nil ||
			validateProbeTarget(a.profile, a.binding, a.helper, a.lab) != nil ||
			!a.probe.ValidForCapability(a.probeCapability, a.probeSentAt, a.probeReceivedAt) {
			return netip.Addr{}, time.Time{}, "", invalid
		}
		return a.probe.IPv4, a.probe.ObservedAt, a.probe.AttemptNonce, nil
	}
	expected, err := NewLabRouteProbeIntent(target.ProfileID, target.Namespace, target.IdentIPv4, target.TunnelGeneration)
	if err != nil || claims.Intent != expected || a.routeProbe == nil || a.helper.Interface < LabRouteProbeInterface ||
		validateDoubleHopProbeTarget(a.profile, a.binding, a.helper, a.lab, target) != nil ||
		!a.routeProbe.ValidForCapability(a.probeCapability, a.probeSentAt, a.probeReceivedAt) {
		return netip.Addr{}, time.Time{}, "", invalid
	}
	return a.routeProbe.Exit.IPv4, a.routeProbe.ObservedAt, a.routeProbe.AttemptNonce, nil
}

// validateCandidateAdmission: the eligibility deadline never extends the evidence. It is the earlier
// of 60 s after the probe was sent and the helper's deadline minus the 5 s clock-skew margin.
func validateCandidateAdmission(a candidateAdmission, now time.Time) (admittedCandidate, error) {
	invalid := ErrReservationCandidateInvalid

	if a.runtime.ID != a.target.RuntimeID ||
		a.runtime.PublicKeySHA256 != a.target.PublicKeySHA256 ||
		!validRuntimeTarget(a.runtime.Provider, a.runtime.Target) ||
		a.runtime.TrustedAt.IsZero() ||
		a.runtime.TrustedAt.After(a.probeSentAt) {
		return admittedCandidate{}, invalid
	}

	if len(a.publicKey) != ed25519.PublicKeySize || LabPublicKeySHA256(a.publicKey) != a.runtime.PublicKeySHA256 {
		return admittedCandidate{}, invalid
	}

	verifiedIPv4, verifiedObservedAt, evidenceNonce, err := a.validateProbeEvidence()
	if err != nil {
		return admittedCandidate{}, err
	}
	if a.rebuild != nil {
		trust := ReservationContext{Profile: a.profile, Binding: a.binding, Runtime: a.runtime, Helper: a.helper, Lab: a.lab}
		if !a.rebuild.validForTrust(trust) {
			return admittedCandidate{}, ErrRouteRebuildIdentity
		}
		if err := a.rebuild.checkTarget(a.target); err != nil {
			return admittedCandidate{}, err
		}
		if err := a.rebuild.checkExit(verifiedIPv4); err != nil {
			return admittedCandidate{}, err
		}
	}

	c := a.receipt

	if !c.MatchesCapability(a.reserveCapability) ||
		c.LabMultiProbeTarget != a.target ||
		c.EvidenceNonce != a.probeCapability.Claims.Nonce ||
		c.EvidenceNonce != evidenceNonce ||
		c.IPv4 != verifiedIPv4 ||
		!c.ObservedAt.Equal(verifiedObservedAt) {
		return admittedCandidate{}, invalid
	}

	if !verifyIssuedLabCapability(a.publicKey, a.probeCapability) ||
		!verifyIssuedLabCapability(a.publicKey, a.reserveCapability) {
		return admittedCandidate{}, invalid
	}

	claims := a.reserveCapability.Claims

	if claims.IssuedAt <= 0 ||
		claims.NotAfter <= claims.IssuedAt ||
		claims.NotAfter-claims.IssuedAt > 30 ||
		// IssuedAt has 1 s resolution; the monotonic order of probe receipt and send is checked below.
		claims.IssuedAt < a.probeReceivedAt.Unix() ||
		a.reserveSentAt.Before(time.Unix(claims.IssuedAt, 0)) ||
		a.reserveSentAt.Unix() >= claims.NotAfter {
		return admittedCandidate{}, invalid
	}

	// One controller operation, one host clock, in order.
	if !stableReservationClock(a.probeSentAt, a.probeReceivedAt) ||
		!stableReservationClock(a.probeReceivedAt, a.reserveSentAt) ||
		!stableReservationClock(a.reserveSentAt, a.reserveReceivedAt) ||
		!stableReservationClock(a.reserveReceivedAt, now) ||
		!stableReservationClock(a.probeSentAt, now) {
		return admittedCandidate{}, invalid
	}

	helperRemaining := c.ExpiresAt.Add(-labProbeClockSkew).Round(0).Sub(now.Round(0))
	hostRemaining := a.probeSentAt.Add(labGenerationProbeFreshness).Sub(now)

	remaining := min(helperRemaining, hostRemaining)
	if remaining <= 0 {
		return admittedCandidate{}, ErrReservationCandidateExpired
	}

	owner := LeaseOwner{
		ProfileID:        c.ProfileID,
		RuntimeID:        c.RuntimeID,
		HelperEpoch:      c.HelperID,
		Namespace:        c.Namespace,
		TunnelGeneration: c.TunnelGeneration,
	}

	if !owner.Valid() {
		return admittedCandidate{}, invalid
	}

	return admittedCandidate{owner: owner, receipt: c, eligibleUntil: now.Add(remaining)}, nil
}

// candidateEvidenceFresh is the host-side conservative cutoff for signing and submitting a
// candidate request; the helper checks its original monotonic deadline again.
func candidateEvidenceFresh(probeSentAt, observedAt, at time.Time) bool {
	return at.Before(probeSentAt.Add(labGenerationProbeFreshness)) &&
		at.Round(0).Before(observedAt.Add(labGenerationProbeFreshness-labProbeClockSkew))
}

// mintReserveEgressCandidate signs the verified attempt this controller operation just made.
func mintReserveEgressCandidate(signer LabSigner, a candidateAdmission, now time.Time) (LabCapability, error) {
	_, observedAt, nonce, err := a.validateProbeEvidence()
	if err != nil {
		return LabCapability{}, err
	}

	if !stableReservationClock(a.probeSentAt, a.probeReceivedAt) ||
		!stableReservationClock(a.probeReceivedAt, now) ||
		!stableReservationClock(a.probeSentAt, now) {
		return LabCapability{}, ErrReservationCandidateInvalid
	}

	if !candidateEvidenceFresh(a.probeSentAt, observedAt, now) {
		return LabCapability{}, ErrReservationCandidateExpired
	}

	public, err := signer.PublicKey()
	if err != nil {
		return LabCapability{}, err
	}

	if LabPublicKeySHA256(public) != a.helper.PublicKeySHA256 || !verifyIssuedLabCapability(public, a.probeCapability) {
		return LabCapability{}, ErrReservationCandidateInvalid
	}

	intent, err := newLabCandidateIntent(a.target.Policy, a.target.ProfileID, a.target.Namespace, a.target.IdentIPv4,
		a.target.TunnelGeneration, nonce)
	if err != nil {
		return LabCapability{}, err
	}

	capability, err := mintLabCapability(signer, intent, a.helper, now)
	if err != nil {
		return LabCapability{}, err
	}

	if capability.Claims.Nonce == nonce {
		return LabCapability{}, ErrReservationCandidateInvalid
	}

	return capability, nil
}
