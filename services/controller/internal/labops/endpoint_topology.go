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

	var deadline time.Time
	for {
		readCtx, stop := context.WithTimeout(ctx, ProxySetupTimeout)
		read.Ctx = readCtx
		status, err := read.RequireRouteTraffic(plan.ReservationID)
		stop()

		if err == nil {
			if status.AuthorityID != authority.Info().ID || !holdMatchesEndpointPlan(status.Reservation, plan) {
				return labruntime.Errorf(labruntime.CodeOwnershipMismatch, "endpoint reservation changed")
			}
			return nil
		}
		if labruntime.ErrorCode(err) != labruntime.CodeLabBusy {
			return err
		}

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
