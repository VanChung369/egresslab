package helperipc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// RouteProbeTunnelBackend provides the two observations for a diagnostic route probe.
type RouteProbeTunnelBackend interface {
	ProbeConfiguredRouteForGeneration(ctx context.Context, namespace, generation string) (entry, exit MultiProbeObservation, err error)
}

// NewRouteProbeLifecycleWithSlots requires explicit provisioning of the combined diagnostic backend.
func NewRouteProbeLifecycleWithSlots(backend LabBackend, tunnels GenerationProbeTunnelBackend,
	routeProbes RouteProbeTunnelBackend, slots int,
) (*LabLifecycle, error) {
	if backend == nil || tunnels == nil || routeProbes == nil {
		return nil, errLabUnavailable
	}
	l, err := NewGenerationProbeLifecycleWithSlots(backend, tunnels, slots)
	if err != nil {
		return nil, err
	}
	l.routeProbes = routeProbes
	return l, nil
}

func (l *LabLifecycle) routeProbeOperationEnabled() bool {
	return l != nil && l.backend != nil && l.generationProbes != nil && l.multiProbes != nil && l.routeProbes != nil
}

func (l *LabLifecycle) executeRouteProbe(ctx context.Context, req Request, v *helperauth.Verifier) (RouteProbeInfo, error) {
	if req.Version != Version || req.Operation != helperauth.OpPermitRouteProbe || !validRouteProbeIntent(req.Intent) ||
		len(req.Config) != 0 {
		return RouteProbeInfo{}, errLabInvalid
	}
	if !l.routeProbeOperationEnabled() {
		return RouteProbeInfo{}, errLabUnavailable
	}
	if v == nil || req.Capability == nil {
		return RouteProbeInfo{}, errLabAuthorization
	}
	requested := *req.Intent
	release, acquired := l.tryLockProfileOperationMode(requested.ProfileID, profileOperationProbe)
	if !acquired {
		return RouteProbeInfo{}, errLabBusy
	}
	defer release()

	if l.safety.isClosed() || ctx.Err() != nil {
		return RouteProbeInfo{}, errLabUnavailable
	}
	if l.safety.creationBlocked() {
		return RouteProbeInfo{}, errLabUncertain
	}
	lab, exists := l.labs.get(requested.ProfileID)
	if !exists {
		return RouteProbeInfo{}, errLabNotFound
	}
	if lab.Namespace != requested.Namespace {
		return RouteProbeInfo{}, errLabOwnership
	}
	if lab.Topology != LabDoubleHop {
		return RouteProbeInfo{}, errLabInvalid
	}
	if lab.State != LabTunnelConfigured {
		return RouteProbeInfo{}, errLabFaulted
	}
	state, err := l.tunnelStates.requireLocked(lab)
	if err != nil {
		return RouteProbeInfo{}, err
	}
	if !state.doubleHop {
		return RouteProbeInfo{}, errLabUncertain
	}
	if state.preparedLease != nil {
		return RouteProbeInfo{}, errLabBusy
	}
	pin, err := l.multiProbes.MultiProbePolicyPin()
	if err != nil {
		return RouteProbeInfo{}, errLabUnavailable
	}
	generation, err := l.currentGenerationLocked(ctx, lab)
	if err != nil {
		return RouteProbeInfo{}, errLabUncertain
	}
	if generation != requested.TunnelGeneration {
		return RouteProbeInfo{}, errLabAuthorization
	}
	expected, err := helperauth.NewRouteProbeIntent(lab.ProfileID, lab.Namespace, pin.String(), generation)
	if err != nil {
		return RouteProbeInfo{}, errLabUnavailable
	}
	if requested != expected {
		return RouteProbeInfo{}, errLabAuthorization
	}

	var acceptedAt time.Time
	capability := *req.Capability
	if err := l.safety.commitAuthorization(func() error {
		if ctx.Err() != nil {
			return errLabUnavailable
		}
		if err := v.VerifyAndConsume(capability, expected); err != nil {
			return fmt.Errorf("%w: %w", errLabAuthorization, err)
		}
		acceptedAt = time.Now()
		state.clearProbeEvidenceLocked()
		state.localCandidate = nil
		l.labs.beginProbe(lab)
		return nil
	}); err != nil {
		return RouteProbeInfo{}, err
	}
	defer l.labs.endProbe(lab.ProfileID)

	probeCtx, cancel := context.WithDeadline(ctx, acceptedAt.Add(verifiedProbeEvidenceTTL))
	defer cancel()
	entry, exit, probeErr := l.routeProbes.ProbeConfiguredRouteForGeneration(probeCtx, lab.Namespace, generation)
	if err := l.safety.authorizationError(); err != nil {
		return RouteProbeInfo{}, err
	}
	info := RouteProbeInfo{
		ProfileID: lab.ProfileID, Namespace: lab.Namespace, Topology: lab.Topology,
		TunnelGeneration: generation, AttemptNonce: capability.Claims.Nonce,
		Entry: entry, Exit: exit, ObservedAt: entry.ObservedAt,
	}
	if probeErr == nil {
		probeErr = probeCtx.Err()
	}
	if probeErr == nil {
		current, err := l.currentGenerationLocked(probeCtx, lab)
		if err != nil || current != generation {
			probeErr = errors.Join(errLabUncertain, err)
		}
	}
	var verified *verifiedRouteEvidence
	if probeErr == nil {
		now := time.Now()
		if !l.attemptClockStable(acceptedAt, now) {
			probeErr = errClockStepped
		} else {
			verified, probeErr = newVerifiedRouteEvidence(info, capability, acceptedAt, now)
		}
	}
	if probeErr == nil {
		probeErr = l.safety.commitAuthorization(func() error {
			if probeCtx.Err() != nil {
				return errLabUnavailable
			}
			if !verified.fresh(time.Now()) {
				return errVerifiedEvidenceExpired
			}
			l.labs.set(lab.ProfileID, lab)
			state.verifiedRouteEvidence = verified
			return nil
		})
		if probeErr == nil {
			return info, nil
		}
	}

	if err := l.safety.authorizationError(); err != nil {
		return RouteProbeInfo{}, err
	}
	// An accepted attempt has already marked the route faulted and discarded its old evidence.
	lab.State = LabFaulted
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), tunnelCleanupTimeout)
	defer cleanupCancel()
	if err := l.clearTunnelLocked(cleanupCtx, lab); err != nil {
		return RouteProbeInfo{}, errors.Join(errLabUncertain, probeErr, err)
	}
	return RouteProbeInfo{}, fmt.Errorf("%w: combined route probe failed: %v", errLabFaulted, probeErr)
}
