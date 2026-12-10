package labops

import (
	"context"
	"errors"
	"fmt"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// Captured by trusted controller code before recovery.
type routeRebuildPlan struct {
	authorityID     string
	reservationID   string
	owner           control.LeaseOwner
	publicKeySHA256 string
	entryStageID    string
	exitStageID     string
	policy          RecoveryPolicy
}

type routeRebuildResult struct {
	previousReleased bool
	lab              control.LabInfo
	hold             control.EgressReservation
}

type routeRebuildHooks struct {
	beforeRelease func(previous control.EgressReservation) error
	checkpoint    func(string, bool) error
	afterPrepared func(context.Context, *Session, ReserveResult) error
}

// RebuildRouteOnce performs one explicitly approved same-IP rebuild. It stops at a durable hold.
func (s *Session) RebuildRouteOnce(reservationID, entryStageID, exitStageID string) (ReserveResult, error) {
	var empty ReserveResult
	if !control.ValidReservationID(reservationID) || !control.ValidStageID(entryStageID) ||
		!control.ValidStageID(exitStageID) || entryStageID == exitStageID {
		return empty, control.ErrValidation
	}
	authority, _, err := s.OpenReservationAuthority()
	if err != nil {
		return empty, err
	}
	hold, err := authority.Lookup(reservationID)
	if err != nil {
		return empty, ReservationError(err)
	}
	if s.ReservationRoot == nil {
		return empty, control.ErrReservationUnavailable
	}
	root, err := s.ReservationRoot()
	if err != nil {
		return empty, err
	}
	lock, err := control.LockProfileRecovery(root, hold.Owner.ProfileID)
	if errors.Is(err, control.ErrProfileSupervised) {
		return empty, labruntime.Errorf(CodeProfileSupervised, "another process recovers this profile's route")
	}
	if err != nil {
		return empty, err
	}
	defer lock.Close()
	policy := DefaultRecoveryPolicy()
	policy.Enabled, policy.SameIP, policy.MaxAttempts = true, true, 1
	plan := routeRebuildPlan{authorityID: authority.Info().ID, reservationID: hold.ID, owner: hold.Owner,
		publicKeySHA256: hold.PublicKeySHA256, entryStageID: entryStageID, exitStageID: exitStageID, policy: policy}
	result, err := s.rebuildFaultedDoubleHopOnce(s.Ctx, DefaultRecoveryTimings(), plan)
	if err != nil {
		if result.previousReleased {
			if result.lab.Namespace != "" {
				return empty, fmt.Errorf("previous reservation released; inspect rebuilt lab %q and run list-reservations: %w", result.lab.Namespace, err)
			}
			return empty, fmt.Errorf("previous reservation released; inspect the route and run list-reservations: %w", err)
		}
		return empty, err
	}
	return ReserveResult{AuthorityID: authority.Info().ID, Reservation: result.hold, State: "reserved"}, nil
}

func (p routeRebuildPlan) valid() bool {
	return p.policy.Enabled && p.policy.Validate() == nil && p.authorityID != "" && p.publicKeySHA256 != "" &&
		control.ValidReservationID(p.reservationID) && p.owner.Valid() &&
		control.ValidStageID(p.entryStageID) && control.ValidStageID(p.exitStageID) && p.entryStageID != p.exitStageID
}

func checkRebuildStage(stage control.LabStageInfo, profileID, role, expectedID string) error {
	if !stage.Valid() || !stage.Compatible || stage.ProfileID != profileID || stage.Role != role || stage.StageID != expectedID {
		return &RecoveryStop{errors.New("approved route stage changed or is incompatible")}
	}
	return nil
}

func (s *Session) checkRouteRebuildOwner(plan routeRebuildPlan, hold control.EgressReservation) (control.TrustedRuntime, error) {
	if hold.ID != plan.reservationID || hold.Owner != plan.owner || hold.PublicKeySHA256 != plan.publicKeySHA256 {
		return control.TrustedRuntime{}, &RecoveryStop{errors.New("previous reservation changed")}
	}
	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return control.TrustedRuntime{}, err
	}
	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return control.TrustedRuntime{}, err
	}
	if err := RequireSigningRuntime(rt, info); err != nil {
		return control.TrustedRuntime{}, err
	}
	if rt.ID != plan.owner.RuntimeID || info.HelperID != plan.owner.HelperEpoch ||
		info.PublicKeySHA256 != plan.publicKeySHA256 || info.Interface < control.LabRouteProbeInterface {
		return control.TrustedRuntime{}, &RecoveryStop{errors.New("approved recovery runtime changed")}
	}
	binding, exists := state.Binding(plan.owner.ProfileID)
	if !exists || binding.RuntimeID != plan.owner.RuntimeID || binding.Namespace != plan.owner.Namespace ||
		binding.HelperEpoch != plan.owner.HelperEpoch {
		return control.TrustedRuntime{}, &RecoveryStop{errors.New("previous route binding changed")}
	}
	labs, err := s.ListLabs()
	if err != nil {
		return control.TrustedRuntime{}, err
	}
	found := false
	for _, lab := range labs {
		if lab.ProfileID != plan.owner.ProfileID {
			continue
		}
		if found || lab.Namespace != plan.owner.Namespace || lab.Topology != control.TopologyDoubleHop ||
			lab.State != control.LabFaulted {
			return control.TrustedRuntime{}, &RecoveryStop{errors.New("previous route is not the faulted Double-hop lab")}
		}
		found = true
	}
	if !found {
		return control.TrustedRuntime{}, &RecoveryStop{errors.New("previous route ownership unavailable")}
	}
	return rt, nil
}

// rebuildFaultedDoubleHopOnce performs a controlled rebuild that stops at a durable reservation.
func (s *Session) rebuildFaultedDoubleHopOnce(ctx context.Context, timings RecoveryTimings, plan routeRebuildPlan) (routeRebuildResult, error) {
	return s.rebuildFaultedDoubleHop(ctx, timings, plan, routeRebuildHooks{})
}

func (s *Session) rebuildFaultedDoubleHop(ctx context.Context, timings RecoveryTimings, plan routeRebuildPlan, hooks routeRebuildHooks) (routeRebuildResult, error) {
	var result routeRebuildResult
	if ctx == nil || !plan.valid() {
		return result, &RecoveryStop{errors.New("route recovery is not approved")}
	}
	if timings.RouteAttemptLimit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timings.RouteAttemptLimit)
		defer cancel()
	}

	profileID := plan.owner.ProfileID
	unlock, err := s.LockBinding(ctx, profileID, timings.BindingWait)
	if err != nil {
		return result, err
	}
	defer unlock()

	pinned := *s
	pinned.ExpectHelper = plan.owner.HelperEpoch
	pinned.expectRouteRuntime = plan.owner.RuntimeID
	pinned.expectRouteKey = plan.publicKeySHA256
	if hooks.afterPrepared != nil {
		pinned.expectRouteInterface = control.LabRouteTrafficInterface
	}
	// Each phase has OpTimeout of its own, as a Single-hop release, drop and attempt do.
	op, cancel := pinned.operation(ctx, timings)
	defer func() { cancel() }()
	phase := func() error {
		cancel()
		op, cancel = pinned.operation(ctx, timings)
		return ctx.Err()
	}

	authority, keys, err := op.OpenReservationAuthority()
	if err != nil {
		return result, err
	}
	if authority.Info().ID != plan.authorityID {
		return result, &RecoveryStop{control.ErrReservationAuthorityMismatch}
	}
	previous, err := authority.Lookup(plan.reservationID)
	if err != nil {
		return result, ReservationError(err)
	}
	profile, err := LoadProfile(op.DataDir, profileID)
	if err != nil {
		return result, err
	}
	if err := RequireMonitoredConnectProfile(profile); err != nil {
		return result, &RecoveryStop{err}
	}

	rt, err := op.checkRouteRebuildOwner(plan, previous)
	if err != nil {
		return result, err
	}
	transport := op.Provider.Transport()
	if _, supported := transport.(control.RouteReservationTransport); !supported {
		return result, &RecoveryStop{labruntime.Errorf(CodeRouteUnsupported, "runtime transport does not support Double-hop reservation recovery")}
	}
	entry, err := op.RouteStageInfo(profileID, control.RouteStageRoleEntry)
	if err != nil {
		return result, err
	}
	if err := checkRebuildStage(entry, profileID, control.RouteStageRoleEntry, plan.entryStageID); err != nil {
		return result, err
	}
	exit, err := op.RouteStageInfo(profileID, control.RouteStageRoleExit)
	if err != nil {
		return result, err
	}
	if err := checkRebuildStage(exit, profileID, control.RouteStageRoleExit, plan.exitStageID); err != nil {
		return result, err
	}
	if hooks.beforeRelease != nil {
		if err := hooks.beforeRelease(previous); err != nil {
			return result, &RecoveryStop{err}
		}
	}
	if err := phase(); err != nil {
		return result, err
	}

	released, err := authority.ReleaseEgress(op.Ctx, previous.ID, transport, keys, rt)
	if err != nil {
		return result, &RecoveryStop{routeReleaseOutcome(authority, previous.ID, err)}
	}
	if released.Reservation != previous || !released.RevokedLease.GenerationRetired ||
		released.RevokedLease.Intent.TunnelGeneration != previous.Owner.TunnelGeneration {
		return result, &RecoveryStop{control.ErrRouteRebuildRetirementUnconfirmed}
	}
	result.previousReleased = true
	if err := phase(); err != nil {
		return result, &RecoveryStop{err}
	}

	holds, err := authority.List()
	if err != nil {
		return result, &RecoveryStop{ReservationError(err)}
	}
	for _, hold := range holds {
		if hold.Owner.ProfileID == profileID {
			return result, &RecoveryStop{control.ErrReservationProfileHeld}
		}
	}
	if err := ctx.Err(); err != nil {
		return result, &RecoveryStop{err}
	}
	if hooks.checkpoint != nil {
		if err := hooks.checkpoint("attempt", true); err != nil {
			return result, &RecoveryStop{err}
		}
	}
	deleted, err := op.existingLabLocked(profileID, previous.Owner.Namespace, "delete-lab")
	if err != nil {
		return result, &RecoveryStop{fmt.Errorf("delete old route: %w", err)}
	}
	if deleted.ProfileID != profileID || deleted.Namespace != previous.Owner.Namespace || deleted.State != control.LabDeleted {
		return result, &RecoveryStop{control.ErrRouteRebuildIdentity}
	}
	if err := phase(); err != nil {
		return result, &RecoveryStop{err}
	}

	lab, err := op.newLab(profileID, true, true)
	result.lab = lab
	if err != nil {
		return result, &RecoveryStop{fmt.Errorf("create rebuilt route lab: %w", err)}
	}
	if lab.ProfileID != profileID || !control.ValidLabNamespace(lab.Namespace) ||
		lab.Namespace == previous.Owner.Namespace || lab.State != control.LabSealed || lab.Topology != "" {
		return result, &RecoveryStop{control.ErrRouteRebuildIdentity}
	}
	if err := phase(); err != nil {
		return result, &RecoveryStop{err}
	}
	connected, err := op.connectTunnel(profileID, lab.Namespace, plan.entryStageID, plan.exitStageID)
	if err != nil {
		return result, &RecoveryStop{fmt.Errorf("connect rebuilt route: %w", err)}
	}
	if connected.ProfileID != profileID || connected.Namespace != lab.Namespace ||
		connected.Topology != control.TopologyDoubleHop || connected.State != control.LabTunnelConfigured {
		return result, &RecoveryStop{control.ErrRouteRebuildIdentity}
	}
	result.lab = connected
	if err := phase(); err != nil {
		return result, &RecoveryStop{err}
	}

	state, err := control.LoadRuntimeState(op.DataDir)
	if err != nil {
		return result, &RecoveryStop{err}
	}
	currentRT, info, err := op.CurrentRuntime(state)
	if err != nil {
		return result, &RecoveryStop{err}
	}
	if err := RequireSigningRuntime(currentRT, info); err != nil {
		return result, &RecoveryStop{err}
	}
	binding, bound := state.Binding(profileID)
	if !bound || binding.Namespace != connected.Namespace || binding.RuntimeID != previous.Owner.RuntimeID ||
		binding.HelperEpoch != previous.Owner.HelperEpoch {
		return result, &RecoveryStop{control.ErrRouteRebuildIdentity}
	}
	profile, err = LoadProfile(op.DataDir, profileID)
	if err != nil {
		return result, &RecoveryStop{err}
	}
	trust := control.ReservationContext{Profile: profile, Binding: binding, Runtime: currentRT, Helper: info,
		Lab: connected, RuntimeStateDir: op.DataDir}
	var prepared control.LabPreparedLeaseInfo
	if hooks.afterPrepared != nil {
		if hooks.checkpoint != nil {
			if err := hooks.checkpoint("reserve_ip", true); err != nil {
				return result, &RecoveryStop{err}
			}
		}
		var admission control.PreparedEgressResult
		admission, err = authority.ReserveAndPrepareRebuiltRouteEgress(op.Ctx, transport, keys, trust, previous, plan.policy.SameIP)
		result.hold, prepared = admission.Reservation, admission.PreparedLease
	} else {
		result.hold, err = authority.ReserveRebuiltRouteEgress(op.Ctx, transport, keys, trust, previous, plan.policy.SameIP)
	}
	if errors.Is(err, control.ErrRouteRebuildExitChanged) {
		return result, errors.Join(ErrAddressChanged, err)
	}
	if err != nil {
		return result, &RecoveryStop{ReservationError(err)}
	}
	if hooks.afterPrepared != nil {
		if err := phase(); err != nil {
			return result, &RecoveryStop{err}
		}
		reserved := ReserveResult{AuthorityID: authority.Info().ID, Reservation: result.hold, PreparedLease: prepared, State: "prepared"}
		if err := hooks.afterPrepared(op.Ctx, op, reserved); err != nil {
			return result, &RecoveryStop{err}
		}
	}
	return result, nil
}

// Reading the journal aids reconciliation. A failed release never advances this rebuild.
func routeReleaseOutcome(authority *control.ReservationAuthority, reservationID string, err error) error {
	releaseErr := ReservationError(err)
	if !errors.Is(err, control.ErrLeaseRevocationUnconfirmed) && !errors.Is(err, control.ErrReservationReleaseUnconfirmed) {
		return releaseErr
	}
	_, readErr := authority.Lookup(reservationID)
	switch {
	case readErr == nil:
		return fmt.Errorf("%w: previous hold remains in the journal", releaseErr)
	case errors.Is(readErr, control.ErrReservationNotFound):
		return fmt.Errorf("%w: previous hold is absent from the journal", releaseErr)
	default:
		return errors.Join(releaseErr, fmt.Errorf("read journal after release: %w", readErr))
	}
}
