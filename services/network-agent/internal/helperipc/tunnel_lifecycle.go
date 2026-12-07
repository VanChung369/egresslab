package helperipc

import (
	"context"
	"errors"
	"fmt"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	OpDisconnect        = "Disconnect"
	LabTunnelConfigured = "tunnel_configured"
	LabDoubleHop        = "double_hop"
)

// TunnelBackend deliberately exposes no probe, proxy, command or raw configuration.
// ConnectStage wraps ErrStageNotFound or ErrUnderlayUnavailable only when it touched nothing.
type TunnelBackend interface {
	ConnectStage(ctx context.Context, profileID, namespace, stageID string) error
	VerifyConfigured(ctx context.Context, namespace string) error
	CleanupStage(ctx context.Context, namespace string) error
}

type RouteTunnelBackend interface {
	ConnectRouteStage(ctx context.Context, profileID, namespace, entryStageID, exitStageID string) error
}

// NewTunnelLifecycle shares one mutex and ownership registry between labs and the tunnel.
func NewTunnelLifecycle(backend LabBackend, tunnels TunnelBackend) *LabLifecycle {
	l := NewLabLifecycle(backend)
	l.tunnels = tunnels

	return l
}

// errTunnelSlotBusy is LAB_BUSY that does not clear on its own: Disconnect or DeleteLab frees it.
var errTunnelSlotBusy = fmt.Errorf("%w: the managed tunnel slot is held", errLabBusy)

// The caller holds the exclusive l.mu.
func (l *LabLifecycle) connectTunnelLocked(
	ctx context.Context,
	lab LabInfo,
	intent helperauth.Intent,
	capability *helperauth.SignedCapability,
	v *helperauth.Verifier,
) (LabInfo, error) {
	if l.tunnels == nil {
		return LabInfo{}, errLabUnavailable
	}
	isDoubleHop := intent.Operation == helperauth.OpConnectRoute
	route, routeEnabled := l.tunnels.(RouteTunnelBackend)
	if isDoubleHop && (!routeEnabled || l.generationProbes == nil) {
		return LabInfo{}, errLabUnavailable
	}

	if capability == nil || v == nil {
		return LabInfo{}, errLabAuthorization
	}

	if l.safety.creationBlocked() {
		return LabInfo{}, errLabUncertain
	}

	// All refusals come before the capability is consumed.
	switch {
	case lab.State == LabTunnelConfigured:
		return LabInfo{}, errTunnelSlotBusy
	case lab.State != LabSealed:
		return LabInfo{}, errLabFaulted
	}

	sealed := lab
	if isDoubleHop {
		lab.Topology = LabDoubleHop
	}
	if err := l.tunnelStates.canClaimLabLocked(lab); err != nil {
		return LabInfo{}, err
	}
	if isDoubleHop && l.labs.count()+l.tunnelStates.doubleHopCountLocked() >= maxManagedLabs {
		return LabInfo{}, errLabLimit
	}

	if err := v.VerifyAndConsume(*capability, intent); err != nil {
		return LabInfo{}, fmt.Errorf("%w: %w", errLabAuthorization, err)
	}

	// Tracked before any kernel change, in a new state: it inherits no evidence, candidate, lease or
	// proxy stream.
	state, err := l.tunnelStates.claimLocked(lab)
	if err != nil {
		return LabInfo{}, err
	}

	lab.State = LabFaulted
	l.labs.set(lab.ProfileID, lab)

	if isDoubleHop {
		err = route.ConnectRouteStage(ctx, lab.ProfileID, lab.Namespace, intent.EntryStageID, intent.ExitStageID)
	} else {
		err = l.tunnels.ConnectStage(ctx, lab.ProfileID, lab.Namespace, intent.StageID)
	}
	if err != nil {
		// The vault refused the stage, or the backend the underlay, before anything ran: the lab is
		// untouched.
		if errors.Is(err, ErrStageNotFound) || errors.Is(err, ErrUnderlayUnavailable) {
			if retireErr := l.tunnelStates.retireLocked(lab, state); retireErr != nil {
				return LabInfo{}, errors.Join(errLabUncertain, err, retireErr)
			}

			l.labs.set(lab.ProfileID, sealed)

			return LabInfo{}, err
		}

		// Even a clean rollback leaves the lab faulted: only DeleteLab clears it.
		return LabInfo{}, fmt.Errorf("%w: connect tunnel: %w", errLabUncertain, err)
	}

	lab.State = LabTunnelConfigured
	l.labs.set(lab.ProfileID, lab)

	return lab, nil
}

// cleanupStateLocked is the registry's, except that a contained lab stays inconsistent. The caller holds
// l.mu, exclusive or shared with the profile's guard.
func (l *LabLifecycle) cleanupStateLocked(lab LabInfo) (*profileTunnelState, error) {
	if l.safety.isContained(lab.ProfileID) {
		return nil, errLabUncertain
	}

	return l.tunnelStates.cleanupStateLocked(lab)
}

// A failed cleanup faults the lab and keeps the slot. Only a confirmed cleanup retires the slot's
// candidate-bearing generation, and not when the backend names another generation. The caller holds
// l.mu, exclusive or shared with the profile's guard.
func (l *LabLifecycle) clearTunnelLocked(ctx context.Context, lab LabInfo) error {
	state, err := l.cleanupStateLocked(lab)
	if err != nil {
		return l.failTunnelOwnershipLocked(lab)
	}

	if state == nil {
		return nil
	}

	// Before the cleanup, whatever its outcome; dropping authorization proves no cleanup.
	state.invalidateAuthorizationLocked()

	if l.tunnels == nil {
		return l.failTunnelOwnershipLocked(lab)
	}

	generation := state.candidateGeneration
	proofAllowed := true

	// A removed or faulted tunnel has no readable generation; that alone does not refuse proof, but
	// a contradiction seen now or by any earlier read does.
	if generation != "" {
		if l.generationProbes != nil {
			_, _ = l.currentGenerationLocked(ctx, lab)
		}

		proofAllowed = l.generationProbes != nil && !state.candidateGenerationContradicted
	}

	// A containment may have begun since the check above, under another profile's shared lock.
	if l.safety.isContained(lab.ProfileID) {
		return errLabUncertain
	}

	if err := l.tunnels.CleanupStage(ctx, lab.Namespace); err != nil {
		lab.State = LabFaulted
		l.labs.set(lab.ProfileID, lab)

		return fmt.Errorf("%w: tunnel cleanup: %w", errLabUncertain, err)
	}

	// Only now, with the tunnel confirmed gone; the proof only once its state is gone too.
	if err := l.retireConfirmedTunnelLocked(lab, state, generation, proofAllowed); err != nil {
		return l.failTunnelOwnershipLocked(lab)
	}

	if !proofAllowed {
		lab.State = LabFaulted
		lab.Topology = ""
		l.labs.set(lab.ProfileID, lab)

		return fmt.Errorf("%w: contradictory tunnel generation", errLabUncertain)
	}
	// Keep the topology of a faulted candidate-bearing route after confirmed cleanup. Recovery
	// still has to request the retirement receipt for that candidate before releasing its hold.
	if lab.State == LabFaulted && lab.Topology != "" && generation == "" {
		lab.Topology = ""
		l.labs.set(lab.ProfileID, lab)
	}

	return nil
}

// disconnectTunnelLocked keeps the namespace. A configured lab goes back to sealed (and is verified
// as such); a faulted one stays faulted for DeleteLab. The caller holds l.mu, exclusive or shared
// with the profile's guard.
func (l *LabLifecycle) disconnectTunnelLocked(ctx context.Context, lab LabInfo) (LabInfo, error) {
	state, err := l.cleanupStateLocked(lab)
	if err != nil {
		return LabInfo{}, l.failTunnelOwnershipLocked(lab)
	}

	if state == nil {
		if lab.State == LabSealed {
			return l.verifyLocked(ctx, lab)
		}

		return LabInfo{}, errLabFaulted
	}

	if err := l.clearTunnelLocked(ctx, lab); err != nil {
		return LabInfo{}, err
	}

	lab.Topology = ""
	if lab.State == LabFaulted {
		return lab, nil
	}

	lab.State = LabSealed
	l.labs.set(lab.ProfileID, lab)

	return l.verifyLocked(ctx, lab)
}

// verifyTunnelLocked faults the lab on any failed check and removes the tunnel right away, with a
// fresh bounded context. The caller holds l.mu, exclusive or shared with the profile's guard.
func (l *LabLifecycle) verifyTunnelLocked(ctx context.Context, lab LabInfo) (LabInfo, error) {
	if err := l.safety.verificationError(lab.ProfileID); err != nil {
		return LabInfo{}, err
	}

	state, err := l.tunnelStates.requireLocked(lab)
	if err != nil || l.tunnels == nil {
		return LabInfo{}, l.failTunnelOwnershipLocked(lab)
	}

	err = l.tunnels.VerifyConfigured(ctx, lab.Namespace)

	// A containment during the check: no fault, and no new cleanup, from here.
	if safetyErr := l.safety.verificationError(lab.ProfileID); safetyErr != nil {
		return LabInfo{}, safetyErr
	}

	if err == nil {
		return lab, nil
	}

	state.invalidateAuthorizationLocked()
	lab.State = LabFaulted
	l.labs.set(lab.ProfileID, lab)

	cleanupCtx, cancel := context.WithTimeout(context.Background(), tunnelCleanupTimeout)
	defer cancel()

	if cleanupErr := l.clearTunnelLocked(cleanupCtx, lab); cleanupErr != nil {
		return LabInfo{}, errors.Join(errLabUncertain, err, cleanupErr)
	}

	return LabInfo{}, fmt.Errorf("%w: tunnel verification: %w", errLabFaulted, err)
}

func ConnectTunnel(
	ctx context.Context,
	socketPath, profileID, namespace, stageID string,
	capability helperauth.SignedCapability,
) (Response, error) {
	intent := helperauth.Intent{
		Operation: helperauth.OpConnectTunnel,
		ProfileID: profileID,
		Namespace: namespace,
		StageID:   stageID,
	}

	return callRequest(ctx, socketPath, Request{
		Version:    Version,
		Operation:  intent.Operation,
		Intent:     &intent,
		Capability: &capability,
	})
}

func ConnectRoute(ctx context.Context, socketPath, profileID, namespace, entryStageID, exitStageID string,
	capability helperauth.SignedCapability) (Response, error) {
	intent := helperauth.Intent{
		Operation: helperauth.OpConnectRoute, ProfileID: profileID, Namespace: namespace,
		EntryStageID: entryStageID, ExitStageID: exitStageID,
	}
	if !helperauth.ValidRouteConnectIntent(intent) {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid route connect request"}
	}
	return callRequest(ctx, socketPath, Request{
		Version: Version, Operation: intent.Operation, Intent: &intent, Capability: &capability,
	})
}

// DisconnectTunnel needs no capability, so a tunnel can be removed while the controller is
// unreachable.
func DisconnectTunnel(ctx context.Context, socketPath, profileID, namespace string) (Response, error) {
	intent := helperauth.Intent{Operation: OpDisconnect, ProfileID: profileID, Namespace: namespace}

	return callRequest(ctx, socketPath, Request{Version: Version, Operation: OpDisconnect, Intent: &intent})
}
