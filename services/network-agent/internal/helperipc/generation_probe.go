package helperipc

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	OpMultiProbeTarget = "MultiProbeTarget"
	OpRouteProbeTarget = "RouteProbeTarget"

	// Short on purpose, ahead of the candidate reservation.
	verifiedProbeEvidenceTTL = 60 * time.Second
)

var errVerifiedEvidenceExpired = errors.New("verified multi-source evidence expired")

type GenerationProbeTunnelBackend interface {
	MultiProbeTunnelBackend

	CurrentTunnelGeneration(ctx context.Context, namespace string) (string, error)
	ProbeConfiguredMultiForGeneration(ctx context.Context, namespace, generation string) (MultiProbeObservation, error)
}

// NewGenerationProbeLifecycle enables PermitMultiProbeV2 only: PermitMultiProbeV1 and the
// single-source probe stay disabled, so nothing falls back to an unbound probe.
func NewGenerationProbeLifecycle(backend LabBackend, tunnels GenerationProbeTunnelBackend) *LabLifecycle {
	l := NewMultiProbeLifecycle(backend, tunnels)
	l.generationProbes = tunnels

	return l
}

func ValidConfiguredTunnelSlots(slots int) bool {
	switch slots {
	case 1, 2, 4, 8:
		return slots <= maxManagedLabs
	default:
		return false
	}
}

// The slot limit is set before the lifecycle is published and never changes afterwards.
func NewGenerationProbeLifecycleWithSlots(backend LabBackend, tunnels GenerationProbeTunnelBackend,
	slots int) (*LabLifecycle, error) {
	if !ValidConfiguredTunnelSlots(slots) {
		return nil, errors.New("invalid configured tunnel slot limit")
	}

	l := NewGenerationProbeLifecycle(backend, tunnels)
	l.tunnelStates.maxSlots = slots

	return l, nil
}

func (l *LabLifecycle) multiProbeOperationEnabled(op string) bool {
	if l == nil || l.multiProbes == nil {
		return false
	}

	switch op {
	case helperauth.OpPermitMultiProbe:
		return l.generationProbes == nil
	case helperauth.OpPermitMultiProbeV2:
		return l.generationProbes != nil
	default:
		return false
	}
}

// MultiProbeTargetInfo reports helper state, not a verified kernel, and authorizes nothing.
type MultiProbeTargetInfo struct {
	ProfileID        string `json:"profile_id"`
	Namespace        string `json:"namespace"`
	TunnelGeneration string `json:"tunnel_generation"`
	Topology         string `json:"topology,omitempty"`

	MultiProbePolicyInfo
}

func (p *MultiProbeTargetInfo) valid() bool {
	return p != nil &&
		helperauth.ValidProfileID(p.ProfileID) &&
		helperauth.ValidLabNamespace(p.Namespace) &&
		helperauth.ValidTunnelGeneration(p.TunnelGeneration) &&
		validLabTopology(p.Topology) &&
		(p.Policy == helperauth.OpPermitMultiProbeV2 || p.Policy == helperauth.OpPermitRouteProbe && p.Topology == LabDoubleHop) &&
		p.MultiProbePolicyInfo.valid()
}

func validCandidatePolicy(topology, policy string) bool {
	switch topology {
	case "":
		return policy == helperauth.OpPermitMultiProbeV2
	case LabDoubleHop:
		return policy == helperauth.OpPermitRouteProbe
	default:
		return false
	}
}

func validMultiProbeTargetIntent(intent *helperauth.Intent) bool {
	return intent != nil &&
		(intent.Operation == OpMultiProbeTarget || intent.Operation == OpRouteProbeTarget) &&
		helperauth.ValidProfileID(intent.ProfileID) &&
		helperauth.ValidLabNamespace(intent.Namespace) &&
		*intent == (helperauth.Intent{Operation: intent.Operation, ProfileID: intent.ProfileID, Namespace: intent.Namespace})
}

func validMultiProbeTargetResponse(req Request, resp Response) bool {
	if (req.Operation != OpMultiProbeTarget && req.Operation != OpRouteProbeTarget) || !resp.OK {
		return resp.MultiProbeTarget == nil
	}
	target := resp.MultiProbeTarget
	if req.Capability != nil || !validMultiProbeTargetIntent(req.Intent) || req.Intent.Operation != req.Operation ||
		!target.valid() || target.ProfileID != req.Intent.ProfileID || target.Namespace != req.Intent.Namespace {
		return false
	}
	if req.Operation == OpRouteProbeTarget {
		return validCandidatePolicy(target.Topology, target.Policy) && target.Topology == LabDoubleHop
	}
	return target.Policy == helperauth.OpPermitMultiProbeV2
}

// readMultiProbeTarget verifies no kernel, opens no window, consumes nothing and does not wait
// behind a running operation.
func (l *LabLifecycle) readMultiProbeTarget(
	ctx context.Context,
	intent *helperauth.Intent,
	v *helperauth.Verifier,
	runtimeID string,
) (MultiProbeTargetInfo, error) {
	if !validMultiProbeTargetIntent(intent) {
		return MultiProbeTargetInfo{}, errLabInvalid
	}

	if l == nil || l.generationProbes == nil || l.multiProbes == nil || v == nil || ctx.Err() != nil {
		return MultiProbeTargetInfo{}, errLabUnavailable
	}
	routeTarget := intent.Operation == OpRouteProbeTarget
	if routeTarget && !l.routeProbeOperationEnabled() {
		return MultiProbeTargetInfo{}, errLabUnavailable
	}

	// The guard too: currentGenerationLocked may mark this profile's attempt contradicted.
	releaseOperation, acquired := l.tryLockProfileOperationMode(intent.ProfileID, profileOperationMetadata)
	if !acquired {
		return MultiProbeTargetInfo{}, errLabBusy
	}
	defer releaseOperation()

	if l.safety.isClosed() || ctx.Err() != nil {
		return MultiProbeTargetInfo{}, errLabUnavailable
	}

	if l.safety.creationBlocked() {
		return MultiProbeTargetInfo{}, errLabUncertain
	}

	lab, exists := l.labs.get(intent.ProfileID)
	if !exists {
		return MultiProbeTargetInfo{}, errLabNotFound
	}

	if lab.Namespace != intent.Namespace {
		return MultiProbeTargetInfo{}, errLabOwnership
	}
	if routeTarget && lab.Topology != LabDoubleHop {
		return MultiProbeTargetInfo{}, errLabInvalid
	}

	// A sealed lab is healthy but has no tunnel to target; only a faulted one must be deleted.
	switch lab.State {
	case LabTunnelConfigured:
	case LabSealed:
		return MultiProbeTargetInfo{}, errLabInvalid
	default:
		return MultiProbeTargetInfo{}, errLabFaulted
	}

	state, err := l.tunnelStates.requireLocked(lab)
	if err != nil {
		return MultiProbeTargetInfo{}, err
	}
	if routeTarget && !state.doubleHop {
		return MultiProbeTargetInfo{}, errLabUncertain
	}

	generation, err := l.currentGenerationLocked(ctx, lab)
	if err != nil {
		return MultiProbeTargetInfo{}, errLabUncertain
	}

	policy, err := l.multiProbePolicyLocked(v, runtimeID)
	if err != nil {
		return MultiProbeTargetInfo{}, err
	}
	if routeTarget {
		policy.Policy = helperauth.OpPermitRouteProbe
	}

	if ctx.Err() != nil {
		return MultiProbeTargetInfo{}, errLabUnavailable
	}

	result := MultiProbeTargetInfo{
		ProfileID:            lab.ProfileID,
		Namespace:            lab.Namespace,
		TunnelGeneration:     generation,
		Topology:             lab.Topology,
		MultiProbePolicyInfo: policy,
	}

	if !result.valid() {
		return MultiProbeTargetInfo{}, errLabUncertain
	}

	return result, nil
}

// The candidate address and original deadline of an attempt this helper ran and checked.
type verifiedEgressEvidence struct {
	intent   helperauth.Intent
	helperID string
	nonce    string

	ipv4       netip.Addr
	observedAt time.Time

	recordedAt time.Time
	expiresAt  time.Time
}

var errClockStepped = errors.New("wall clock stepped during the attempt")

// wallClockStep is how far the wall clock moved apart from monotonic time between from and to, both
// from time.Now, in either direction.
func wallClockStep(from, to time.Time) time.Duration {
	step := to.Round(0).Sub(from.Round(0)) - to.Sub(from)
	if step < 0 {
		return -step
	}

	return step
}

func (l *LabLifecycle) attemptClockStable(from, to time.Time) bool {
	if l.clockStable != nil {
		return l.clockStable(from, to)
	}

	return evidenceClockStable(from, to)
}

// evidenceClockStable requires to after from, with wall-clock progress within 1 s of monotonic
// progress; both from time.Now. Recorded evidence is then timed on the monotonic clock.
func evidenceClockStable(from, to time.Time) bool {
	elapsed := to.Sub(from)
	step := to.Round(0).Sub(from.Round(0)) - elapsed

	return elapsed >= 0 && step >= -time.Second && step <= time.Second
}

// The deadline is the earlier of 60 s after the helper accepted the capability and 60 s after the
// oldest source observation, on the monotonic clock.
func newVerifiedMultiProbeEvidence(
	info MultiProbeInfo,
	capability helperauth.SignedCapability,
	acceptedAt, now time.Time,
) (*verifiedEgressEvidence, error) {
	intent := capability.Claims.Intent

	if intent.Operation != helperauth.OpPermitMultiProbeV2 ||
		!validMultiProbeForCapability(&info, &intent, &capability) ||
		!multiProbeWithin(&info, acceptedAt, now) ||
		!evidenceClockStable(acceptedAt, now) {
		return nil, errLabUncertain
	}

	expiresAt, err := verifiedProbeExpiry(acceptedAt, info.ObservedAt, now)
	if err != nil {
		return nil, err
	}

	return &verifiedEgressEvidence{
		intent:     intent,
		helperID:   capability.Claims.HelperID,
		nonce:      capability.Claims.Nonce,
		ipv4:       info.IPv4,
		observedAt: info.ObservedAt,
		recordedAt: now,
		expiresAt:  expiresAt,
	}, nil
}

// verifiedProbeExpiry keeps the earlier of the acceptance and oldest observation deadlines.
func verifiedProbeExpiry(acceptedAt, observedAt, now time.Time) (time.Time, error) {
	age := now.Sub(observedAt)
	if age < 0 || age >= verifiedProbeEvidenceTTL {
		return time.Time{}, errVerifiedEvidenceExpired
	}

	expiresAt := acceptedAt.Add(verifiedProbeEvidenceTTL)
	if observedDeadline := now.Add(verifiedProbeEvidenceTTL - age); observedDeadline.Before(expiresAt) {
		expiresAt = observedDeadline
	}
	if !now.Before(expiresAt) {
		return time.Time{}, errVerifiedEvidenceExpired
	}
	return expiresAt, nil
}

// now must come from time.Now.
func (e *verifiedEgressEvidence) fresh(now time.Time) bool {
	return e != nil && freshSince(e.recordedAt, e.observedAt, e.expiresAt, now)
}

// freshSince bounds recorded evidence on the monotonic clock (expiresAt), and by its wall-clock age
// too, so a wall clock that jumped far ahead (a paused VM) ends it. A wall-clock step alone neither
// extends it nor ends it: a VM's time synchronization steps the clock every few seconds.
func freshSince(recordedAt, observedAt, expiresAt, now time.Time) bool {
	return !recordedAt.IsZero() && !now.Before(recordedAt) && now.Before(expiresAt) &&
		now.Sub(observedAt) < verifiedProbeEvidenceTTL
}

func ReadMultiProbeTarget(ctx context.Context, socketPath, profileID, namespace string) (Response, error) {
	intent := helperauth.Intent{Operation: OpMultiProbeTarget, ProfileID: profileID, Namespace: namespace}

	if !validMultiProbeTargetIntent(&intent) {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid multi-source target"}
	}

	return callRequest(ctx, socketPath, Request{Version: Version, Operation: OpMultiProbeTarget, Intent: &intent})
}

// ProbeEgressMultiV2 never falls back to ProbeEgressMulti, and takes no destination or generation
// besides the signed ones.
func ProbeEgressMultiV2(
	ctx context.Context,
	socketPath, profileID, namespace string,
	capability helperauth.SignedCapability,
) (Response, error) {
	intent, err := helperauth.NewGenerationProbeIntent(profileID, namespace, capability.Claims.Intent.ProbeIPv4,
		capability.Claims.Intent.TunnelGeneration)
	if err != nil || capability.Claims.Intent != intent {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid generation-bound capability"}
	}

	return callRequest(ctx, socketPath, Request{
		Version:    Version,
		Operation:  intent.Operation,
		Intent:     &intent,
		Capability: &capability,
	})
}
