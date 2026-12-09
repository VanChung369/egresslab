package labops

import (
	"context"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// RequireEndpointProfile checks local topology support before helper preflight.
func RequireEndpointProfile(profile control.RoutingProfile) error {
	if profile.SingleHop() {
		return RequireSingleHop(profile)
	}
	return RequireMonitoredConnectProfile(profile)
}

func holdMatchesEndpointPlan(hold control.EgressReservation, plan EndpointPlan) bool {
	return hold.ID == plan.ReservationID && hold.Owner == plan.Owner && hold.IPv4.String() == plan.IPv4 &&
		hold.PublicKeySHA256 == plan.PublicKeySHA256
}

// RequireEndpointTraffic checks the live lease before the listener binds its port.
func (s *Session) RequireEndpointTraffic(ctx context.Context, plan EndpointPlan, authority *control.ReservationAuthority, recovering bool) error {
	if ctx == nil || authority == nil {
		return control.ErrValidation
	}
	read := *s
	read.Ctx = ctx
	if !plan.DoubleHop {
		if err := read.RequirePreparingHelper(ctx, plan.Owner, plan.PublicKeySHA256); err != nil {
			return err
		}
		return read.RequirePreparedLease(plan.ProfileID, plan.Namespace, plan.ReservationID, authority.Info().ID, recovering)
	}
	if recovering {
		return labruntime.Errorf(CodeRouteUnsupported, "disable automatic recovery before starting Double-hop endpoints")
	}

	// The first read has ProxySetupTimeout; one retried after LAB_BUSY ends with the busy wait.
	var (
		deadline time.Time
		busy     error
	)
	for {
		bound := ProxySetupTimeout
		if busy != nil {
			bound = min(bound, time.Until(deadline))
		}
		readCtx, stop := context.WithTimeout(ctx, bound)
		read.Ctx = readCtx
		status, err := read.RequireRouteTraffic(plan.ReservationID)
		capped := bound < ProxySetupTimeout && readCtx.Err() != nil && ctx.Err() == nil
		stop()

		if err == nil {
			if status.AuthorityID != authority.Info().ID || !holdMatchesEndpointPlan(status.Reservation, plan) {
				return labruntime.Errorf(labruntime.CodeOwnershipMismatch, "endpoint reservation changed")
			}
			return nil
		}
		if capped {
			return busy
		}
		if labruntime.ErrorCode(err) != labruntime.CodeLabBusy {
			return err
		}
		busy = err

		if deadline.IsZero() {
			deadline = time.Now().Add(s.leaseBusyWait())
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		if err := sleep(ctx, min(s.leaseBusyGap(), remaining)); err != nil {
			return err
		}
	}
}
