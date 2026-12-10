package control

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

type ReservationTransport interface {
	MultiProbeTarget(ctx context.Context, profileID, namespace string) (LabMultiProbeTarget, error)
	ProbeEgressMulti(ctx context.Context, profileID, namespace string, capability LabCapability) (LabMultiProbeInfo, error)
	ReserveEgressCandidate(ctx context.Context, profileID, namespace string, capability LabCapability) (LabCandidateInfo, error)
}

// RouteReservationTransport is the additional transport for a provisioned double-hop helper.
type RouteReservationTransport interface {
	RouteProbeTarget(ctx context.Context, profileID, namespace string) (LabMultiProbeTarget, error)
	ProbeEgressRoute(ctx context.Context, profileID, namespace string, capability LabCapability) (LabRouteProbeInfo, error)
	ReserveRouteEgressCandidate(ctx context.Context, profileID, namespace string, capability LabCapability) (LabCandidateInfo, error)
}

// ReservationContext comes from the trusted controller state and the runtime currently in use,
// never from an HTTP request or user-supplied JSON. The transport must belong to the same provider
// target as Runtime, as the CLI's currentRuntime ensures: the workflow cannot check that, and a
// transport to another runtime could echo this runtime's public identity and fabricate evidence.
// RuntimeStateDir is the controller's own data folder, whose runtimes.json Runtime and Binding were
// read from; the commit checks them there again.
type ReservationContext struct {
	Profile RoutingProfile
	Binding RuntimeBinding
	Runtime TrustedRuntime
	Helper  LabHelperInfo
	Lab     LabInfo

	RuntimeStateDir string
}

func (c ReservationContext) validAt(now time.Time) bool {
	var err error
	if c.Profile.DirectDoubleHop() && c.Helper.Interface >= LabRouteProbeInterface {
		err = validateConfiguredProbeBinding(c.Profile, c.Binding, c.Helper, c.Lab)
	} else {
		err = validateProbeTarget(c.Profile, c.Binding, c.Helper, c.Lab)
	}
	if err != nil {
		return false
	}

	return c.Helper.AuthorizationConfigured &&
		c.Helper.Valid() &&
		c.Runtime.ID == c.Helper.RuntimeID &&
		c.Runtime.PublicKeySHA256 == c.Helper.PublicKeySHA256 &&
		validRuntimeTarget(c.Runtime.Provider, c.Runtime.Target) &&
		!c.Runtime.TrustedAt.IsZero() &&
		!c.Runtime.TrustedAt.After(now) &&
		now.Unix() > 0
}

// ReserveVerifiedEgress makes one attempt: no activation, retry or release. A raw directory is not
// enough to run the production workflow.
func (a *ReservationAuthority) ReserveVerifiedEgress(
	ctx context.Context,
	transport ReservationTransport,
	signer LabSigner,
	trust ReservationContext,
) (EgressReservation, error) {
	journal, err := a.journal()
	if err != nil {
		return EgressReservation{}, err
	}

	if trust.Runtime.PublicKeySHA256 != a.info.PublicKeySHA256 {
		return EgressReservation{}, ErrReservationAuthorityMismatch
	}

	return reserveVerifiedEgressJournalAt(ctx, journal, transport, signer, trust, time.Now)
}

// reservationPreflight only rejects early (missing or corrupt journal, a profile already held, a
// full registry or history) before any runtime call; the durable transaction decides uniqueness.
func reservationPreflight(journal reservationJournalSpec, profileID string, rebuild *routeRebuildConstraint) error {
	state, err := loadReservationJournalState(journal)
	if err != nil {
		return err
	}
	if err := state.checkRouteRebuildHistory(rebuild); err != nil {
		return err
	}

	items := state.registry.snapshot()

	for _, item := range items {
		if item.Owner.ProfileID == profileID {
			return ErrReservationProfileHeld
		}
	}

	if len(items) >= maxEgressReservations || len(state.seenIDs) >= maxHistoricalReservations {
		return ErrReservationLimit
	}

	return nil
}

// reservationCapabilitySendValid checks a capability again right before it is submitted: the key
// store (DPAPI, Keychain) can be slow.
func reservationCapabilitySendValid(capability LabCapability, mintedAt, sentAt time.Time) bool {
	claims := capability.Claims

	return claims.Version == 1 &&
		claims.IssuedAt == mintedAt.Unix() &&
		claims.IssuedAt > 0 &&
		claims.NotAfter > claims.IssuedAt &&
		claims.NotAfter-claims.IssuedAt <= 30 &&
		stableReservationClock(mintedAt, sentAt) &&
		sentAt.Unix() >= claims.IssuedAt &&
		sentAt.Unix() < claims.NotAfter
}

// reserveVerifiedEgressAt never holds the journal lock across runtime calls: preflight, then the
// probe verification and the candidate, then one durable transaction that reloads the journal. A
// phase that fails stops every later one; consumed helper evidence is not restored.
func reserveVerifiedEgressAt(
	ctx context.Context,
	dataDir string,
	transport ReservationTransport,
	signer LabSigner,
	trust ReservationContext,
	now func() time.Time,
) (EgressReservation, error) {
	return reserveVerifiedEgressJournalAt(ctx, legacyReservationJournal(dataDir), transport, signer, trust, now)
}

func reserveVerifiedEgressJournalAt(
	ctx context.Context,
	journal reservationJournalSpec,
	transport ReservationTransport,
	signer LabSigner,
	trust ReservationContext,
	now func() time.Time,
) (EgressReservation, error) {
	return reserveVerifiedEgressWithConstraintAt(ctx, journal, transport, signer, trust, nil, now)
}

func reserveVerifiedEgressWithConstraintAt(
	ctx context.Context,
	journal reservationJournalSpec,
	transport ReservationTransport,
	signer LabSigner,
	trust ReservationContext,
	rebuild *routeRebuildConstraint,
	now func() time.Time,
) (EgressReservation, error) {
	if ctx == nil || transport == nil || signer == nil || now == nil || !filepath.IsAbs(trust.RuntimeStateDir) {
		return EgressReservation{}, ErrReservationUnavailable
	}

	if err := ctx.Err(); err != nil {
		return EgressReservation{}, err
	}

	startedAt := now()
	if !trust.validAt(startedAt) {
		return EgressReservation{}, ErrReservationCandidateInvalid
	}
	if !rebuild.validForTrust(trust) {
		return EgressReservation{}, ErrRouteRebuildIdentity
	}

	readTarget := transport.MultiProbeTarget
	reserveCandidate := transport.ReserveEgressCandidate
	var routeTransport RouteReservationTransport
	if trust.Profile.DirectDoubleHop() {
		var ok bool
		routeTransport, ok = transport.(RouteReservationTransport)
		if !ok {
			return EgressReservation{}, ErrReservationUnavailable
		}
		readTarget = routeTransport.RouteProbeTarget
		reserveCandidate = routeTransport.ReserveRouteEgressCandidate
	}

	public, err := signer.PublicKey()
	if err != nil {
		return EgressReservation{}, err
	}

	if len(public) != ed25519.PublicKeySize || LabPublicKeySHA256(public) != trust.Runtime.PublicKeySHA256 {
		return EgressReservation{}, ErrReservationCandidateInvalid
	}

	profileID, namespace := trust.Profile.ID, trust.Binding.Namespace

	if err := reservationPreflight(journal, profileID, rebuild); err != nil {
		return EgressReservation{}, fmt.Errorf("reservation preflight: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return EgressReservation{}, err
	}

	target, err := readTarget(ctx, profileID, namespace)
	if err != nil {
		return EgressReservation{}, fmt.Errorf("discover probe target: %w", err)
	}
	if err := rebuild.checkTarget(target); err != nil {
		return EgressReservation{}, err
	}

	if !target.Matches(trust.Helper, trust.Binding) ||
		!validLabCandidatePolicy(target.Topology, target.Policy) ||
		target.RuntimeID != trust.Runtime.ID ||
		target.PublicKeySHA256 != trust.Runtime.PublicKeySHA256 {
		return EgressReservation{}, ErrReservationCandidateInvalid
	}

	if err := ctx.Err(); err != nil {
		return EgressReservation{}, err
	}

	probeMintedAt := now()
	if !stableReservationClock(startedAt, probeMintedAt) {
		return EgressReservation{}, ErrReservationCandidateInvalid
	}

	mintProbe := MintPermitMultiProbeV2
	if routeTransport != nil {
		mintProbe = mintPermitRouteProbe
	}
	probeCapability, err := mintProbe(signer, trust.Profile, trust.Binding, trust.Helper, trust.Lab,
		target, probeMintedAt)
	if err != nil {
		return EgressReservation{}, err
	}

	probeSentAt := now()
	if !reservationCapabilitySendValid(probeCapability, probeMintedAt, probeSentAt) {
		return EgressReservation{}, ErrReservationCandidateExpired
	}

	if err := ctx.Err(); err != nil {
		return EgressReservation{}, err
	}

	var probe LabMultiProbeInfo
	var routeProbe *LabRouteProbeInfo
	if routeTransport != nil {
		var info LabRouteProbeInfo
		info, err = routeTransport.ProbeEgressRoute(ctx, profileID, namespace, probeCapability)
		routeProbe = &info
	} else {
		probe, err = transport.ProbeEgressMulti(ctx, profileID, namespace, probeCapability)
	}
	probeReceivedAt := now()
	if err != nil {
		return EgressReservation{}, fmt.Errorf("verify egress: %w", err)
	}
	// Built only from this operation's own observations.
	admission := candidateAdmission{
		profile: trust.Profile, binding: trust.Binding, runtime: trust.Runtime, helper: trust.Helper, lab: trust.Lab,
		publicKey: public, target: target, probe: probe, routeProbe: routeProbe, rebuild: rebuild,
		probeCapability: probeCapability, probeSentAt: probeSentAt, probeReceivedAt: probeReceivedAt,
	}
	verifiedIPv4, observedAt, _, err := admission.validateProbeEvidence()
	if err != nil || !stableReservationClock(probeSentAt, probeReceivedAt) {
		return EgressReservation{}, ErrReservationCandidateInvalid
	}
	if err := rebuild.checkExit(verifiedIPv4); err != nil {
		return EgressReservation{}, err
	}

	if err := ctx.Err(); err != nil {
		return EgressReservation{}, err
	}

	// Consume exactly that verified attempt.
	reserveMintedAt := now()

	reserveCapability, err := mintReserveEgressCandidate(signer, admission, reserveMintedAt)
	if err != nil {
		return EgressReservation{}, err
	}

	// A slow key store can push the submission past the evidence cutoff; consuming the evidence then
	// would only waste it.
	reserveSentAt := now()
	if !reservationCapabilitySendValid(reserveCapability, reserveMintedAt, reserveSentAt) ||
		!candidateEvidenceFresh(probeSentAt, observedAt, reserveSentAt) {
		return EgressReservation{}, ErrReservationCandidateExpired
	}

	if err := ctx.Err(); err != nil {
		return EgressReservation{}, err
	}

	receipt, err := reserveCandidate(ctx, profileID, namespace, reserveCapability)
	reserveReceivedAt := now()

	if err != nil {
		return EgressReservation{}, fmt.Errorf("consume verified evidence: %w", err)
	}

	admission.receipt = receipt
	admission.reserveCapability = reserveCapability
	admission.reserveSentAt = reserveSentAt
	admission.reserveReceivedAt = reserveReceivedAt

	if err := ctx.Err(); err != nil {
		return EgressReservation{}, err
	}

	// The authoritative admission, ownership and uniqueness check, under the journal's OS lock.
	hold, err := reserveDurableEgressJournalForRuntime(ctx, journal, admission, trust.RuntimeStateDir, now)
	if err != nil {
		return hold, fmt.Errorf("commit durable reservation: %w", err)
	}

	// The hold is durable from here on; neither cancellation nor expiry releases it.
	if err := ctx.Err(); err != nil {
		if rebuild != nil {
			return hold, errors.Join(ErrReservationStateUncertain, err)
		}
		return EgressReservation{}, errors.Join(ErrReservationStateUncertain, err)
	}

	if !hold.FreshAt(now()) {
		if rebuild != nil {
			return hold, ErrReservationCommittedExpired
		}
		return EgressReservation{}, ErrReservationCommittedExpired
	}

	return hold, nil
}
