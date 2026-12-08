package labops

import (
	"context"
	"errors"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// RouteRecoveryApproval pins the runtime, role-specific stages and policy while endpoints serve.
type RouteRecoveryApproval struct {
	authorityID     string
	profileID       string
	runtimeID       string
	helperEpoch     string
	publicKeySHA256 string
	entryStageID    string
	exitStageID     string
	policy          RecoveryPolicy
}

func (a RouteRecoveryApproval) matches(plan EndpointPlan, authority *control.ReservationAuthority, policy RecoveryPolicy) bool {
	return authority != nil && plan.DoubleHop && a.policy.Enabled && a.policy.Validate() == nil && a.policy == policy &&
		a.authorityID == authority.Info().ID && a.profileID == plan.ProfileID && a.runtimeID == plan.RuntimeID &&
		a.helperEpoch == plan.Owner.HelperEpoch && a.publicKeySHA256 == plan.PublicKeySHA256 &&
		control.ValidStageID(a.entryStageID) && control.ValidStageID(a.exitStageID) && a.entryStageID != a.exitStageID
}

func (s *Session) CaptureRouteRecoveryApproval(ctx context.Context, plan EndpointPlan, authority *control.ReservationAuthority,
	policy RecoveryPolicy,
) (RouteRecoveryApproval, error) {
	var empty RouteRecoveryApproval
	if ctx == nil || authority == nil || !plan.DoubleHop || !policy.Enabled || policy.Validate() != nil {
		return empty, control.ErrValidation
	}
	unlock, err := s.LockBinding(ctx, plan.ProfileID, s.longBindingWait())
	if err != nil {
		return empty, err
	}
	defer unlock()

	opCtx, cancel := context.WithTimeout(ctx, ProxySetupTimeout)
	defer cancel()
	op := *s
	op.Ctx = opCtx
	op.ExpectHelper = plan.Owner.HelperEpoch
	op.expectRouteRuntime = plan.RuntimeID
	op.expectRouteKey = plan.PublicKeySHA256
	op.expectRouteInterface = control.LabRouteTrafficInterface

	current, err := ReadDesktopEndpointPlan(op.DataDir, plan.EndpointID, authority)
	if err != nil {
		return empty, ReservationError(err)
	}
	if current != plan {
		return empty, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "endpoint changed before recovery approval")
	}

	entry, err := op.RouteStageInfo(plan.ProfileID, control.RouteStageRoleEntry)
	if err != nil {
		return empty, err
	}
	if err := checkRebuildStage(entry, plan.ProfileID, control.RouteStageRoleEntry, entry.StageID); err != nil {
		return empty, err
	}
	exit, err := op.RouteStageInfo(plan.ProfileID, control.RouteStageRoleExit)
	if err != nil {
		return empty, err
	}
	if err := checkRebuildStage(exit, plan.ProfileID, control.RouteStageRoleExit, exit.StageID); err != nil {
		return empty, err
	}
	if entry.StageID == exit.StageID {
		return empty, control.ErrValidation
	}
	if err := op.RequireEndpointTraffic(opCtx, plan, authority, false); err != nil {
		return empty, err
	}
	return RouteRecoveryApproval{authorityID: authority.Info().ID, profileID: plan.ProfileID, runtimeID: plan.RuntimeID,
		helperEpoch: plan.Owner.HelperEpoch, publicKeySHA256: plan.PublicKeySHA256, entryStageID: entry.StageID,
		exitStageID: exit.StageID, policy: policy}, nil
}

// RunDoubleHop performs one attempt for a confirmed route fault.
func (r *Recovery) RunDoubleHop(ctx context.Context, faulted *EndpointLive, approval RouteRecoveryApproval) error {
	if ctx == nil || r.Session == nil || r.Authority == nil || r.Budget == nil || r.Preflight == nil || r.Rebuilt == nil || faulted == nil {
		return &RecoveryStop{control.ErrValidation}
	}
	if !approval.matches(faulted.Plan, r.Authority, r.Policy) {
		return &RecoveryStop{errors.New("route recovery approval changed")}
	}
	if !holdMatchesEndpointPlan(faulted.Hold, faulted.Plan) {
		return &RecoveryStop{control.ErrRouteRebuildIdentity}
	}
	plan := routeRebuildPlan{authorityID: approval.authorityID, reservationID: faulted.Plan.ReservationID,
		owner: faulted.Plan.Owner, publicKeySHA256: approval.publicKeySHA256, entryStageID: approval.entryStageID,
		exitStageID: approval.exitStageID, policy: approval.policy}

	return r.exclusive(ctx, "release", func() error {
		result, err := r.Session.rebuildFaultedDoubleHop(ctx, r.Timings, plan, routeRebuildHooks{
			beforeRelease: func(previous control.EgressReservation) error {
				if previous != faulted.Hold {
					return control.ErrRouteRebuildIdentity
				}
				if err := r.Preflight(); err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				now := time.Now()
				if r.Budget.Exhausted(now) {
					return ErrRecoveryExceeded
				}
				r.Budget.Spend(now)
				if r.RecordAttempt != nil {
					return r.RecordAttempt(r.Budget.Used(now), r.Budget.Limit())
				}
				return nil
			},
			checkpoint: r.Checkpoint, afterPrepared: r.Rebuilt,
		})
		if err != nil {
			r.log("double-hop recovery stopped: previous_released=%t lab=%s hold=%s", result.previousReleased, result.lab.Namespace, result.hold.ID)
		}
		return err
	})
}

func (s *Session) recoveredDoubleHopEndpoint(ctx context.Context, authority *control.ReservationAuthority, reserved ReserveResult,
	faulted *EndpointLive,
) (*EndpointLive, error) {
	receipt := reserved.PreparedLease
	hold := reserved.Reservation
	if ctx == nil || authority == nil || reserved.State != "prepared" || reserved.AuthorityID != authority.Info().ID ||
		!receipt.Valid() || receipt.AuthorityID != reserved.AuthorityID || receipt.Topology != control.TopologyDoubleHop ||
		receipt.ReservationID != hold.ID || receipt.Namespace != hold.Owner.Namespace || receipt.ProfileID != hold.Owner.ProfileID ||
		receipt.TunnelGeneration != hold.Owner.TunnelGeneration || receipt.RuntimeID != hold.Owner.RuntimeID ||
		receipt.HelperID != hold.Owner.HelperEpoch || receipt.PublicKeySHA256 != hold.PublicKeySHA256 || receipt.IPv4 != hold.IPv4 ||
		receipt.IdentIPv4 != hold.IdentIPv4 || receipt.ReservationNonce != hold.ReservationNonce || receipt.EvidenceNonce != hold.EvidenceNonce {
		return nil, &RecoveryStop{control.ErrRouteRebuildIdentity}
	}

	old := faulted.Plan
	plan, err := ReadDesktopEndpointPlan(s.DataDir, old.EndpointID, authority)
	if err != nil {
		return nil, &RecoveryStop{ReservationError(err)}
	}
	if !SameServedEndpoint(plan.EndpointRoute, old.EndpointRoute) || !holdMatchesEndpointPlan(hold, plan) ||
		plan.ReservationID == old.ReservationID || plan.Namespace == old.Namespace ||
		plan.Owner.TunnelGeneration == old.Owner.TunnelGeneration || plan.Owner.HelperEpoch != old.Owner.HelperEpoch {
		return nil, &RecoveryStop{control.ErrRouteRebuildIdentity}
	}
	if err := s.RequireEndpointTraffic(ctx, plan, authority, false); err != nil {
		return nil, &RecoveryStop{err}
	}
	live, err := s.EndpointLive(old.EndpointID, plan, authority)
	if err != nil {
		return nil, &RecoveryStop{err}
	}
	return live, nil
}
