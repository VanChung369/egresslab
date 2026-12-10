package labops

import (
	"context"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func (s *Session) PrepareMonitoredRoute(profileID, namespace string) (control.RouteValidationReport, error) {
	var empty control.RouteValidationReport
	if !control.ValidProfileID(profileID) || !control.ValidLabNamespace(namespace) {
		return empty, control.ErrValidation
	}
	unlock, err := s.LockBinding(s.Ctx, profileID, s.longBindingWait())
	if err != nil {
		return empty, err
	}
	defer unlock()
	return s.prepareMonitoredRouteLocked(profileID, namespace, callBounds{})
}

// callBounds bound each helper call of a monitored preparation on its own; zero leaves a call to the
// session's context.
type callBounds struct {
	read, step, probe time.Duration
	faulted           *bool // set once the route probe faulted the route
}

func (b callBounds) call(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	if bound <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, bound)
}

func (b callBounds) within(s *Session, bound time.Duration, run func(*Session) error) error {
	ctx, cancel := b.call(s.Ctx, bound)
	defer cancel()
	op := *s
	op.Ctx = ctx
	return run(&op)
}

// boundedRouteCalls gives the reservation's probe, candidate and preparation each its own bound, so a
// slow probe does not cut the calls after it.
type boundedRouteCalls struct {
	control.LeasePreparationTransport
	route  control.RouteReservationTransport
	bounds callBounds
}

func (t boundedRouteCalls) RouteProbeTarget(ctx context.Context, profileID, namespace string) (control.LabMultiProbeTarget, error) {
	ctx, cancel := t.bounds.call(ctx, t.bounds.read)
	defer cancel()
	return t.route.RouteProbeTarget(ctx, profileID, namespace)
}

func (t boundedRouteCalls) ProbeEgressRoute(ctx context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabRouteProbeInfo, error) {
	ctx, cancel := t.bounds.call(ctx, t.bounds.probe)
	defer cancel()
	info, err := t.route.ProbeEgressRoute(ctx, profileID, namespace, capability)
	if t.bounds.faulted != nil && labruntime.ErrorCode(err) == labruntime.CodeLabFaulted {
		*t.bounds.faulted = true
	}
	return info, err
}

func (t boundedRouteCalls) ReserveRouteEgressCandidate(ctx context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabCandidateInfo, error) {
	ctx, cancel := t.bounds.call(ctx, t.bounds.step)
	defer cancel()
	return t.route.ReserveRouteEgressCandidate(ctx, profileID, namespace, capability)
}

func (t boundedRouteCalls) PrepareEgressLease(ctx context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabPreparedLeaseInfo, error) {
	ctx, cancel := t.bounds.call(ctx, t.bounds.step)
	defer cancel()
	return t.LeasePreparationTransport.PrepareEgressLease(ctx, profileID, namespace, capability)
}

func (s *Session) prepareMonitoredRouteLocked(profileID, namespace string, bounds callBounds) (control.RouteValidationReport, error) {
	var empty control.RouteValidationReport
	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return empty, err
	}
	if !profile.DirectDoubleHop() || !profile.UniqueIPRequired || !profile.KillSwitchRequired {
		return empty, labruntime.Errorf(CodeRouteUnsupported, "monitored validation requires a strict double-hop profile")
	}
	authority, keys, err := s.OpenReservationAuthority()
	if err != nil {
		return empty, err
	}
	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return empty, err
	}
	var (
		rt   control.TrustedRuntime
		info control.LabHelperInfo
	)
	if err := bounds.within(s, bounds.read, func(read *Session) (err error) {
		rt, info, err = read.CurrentRuntime(state)
		return err
	}); err != nil {
		return empty, err
	}
	if err := RequireSigningRuntime(rt, info); err != nil {
		return empty, err
	}
	if info.Interface < control.LabRouteMonitorInterface {
		return empty, labruntime.Errorf(labruntime.CodeOperationDisabled, "helper does not support monitored double-hop leases")
	}
	if rt.PublicKeySHA256 != authority.Info().PublicKeySHA256 {
		return empty, ReservationError(control.ErrReservationAuthorityMismatch)
	}
	binding, bound := state.Binding(profileID)
	if !bound || binding.RuntimeID != rt.ID || binding.Namespace != namespace || binding.HelperEpoch != info.HelperID {
		return empty, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "missing or stale route binding")
	}
	transport := s.Provider.Transport()
	route, ok := transport.(control.RouteReservationTransport)
	if !ok {
		return empty, labruntime.Errorf(CodeRouteUnsupported, "runtime lacks combined route verification")
	}
	var labs []control.LabInfo
	if err := bounds.within(s, bounds.read, func(read *Session) (err error) {
		labs, err = transport.ListLabs(read.Ctx)
		return err
	}); err != nil {
		return empty, err
	}
	var lab control.LabInfo
	for _, item := range labs {
		if item.ProfileID != profileID {
			continue
		}
		if lab.ProfileID != "" {
			return empty, labruntime.Errorf(labruntime.CodeStateUncertain, "duplicate profile lab")
		}
		lab = item
	}
	if lab.ProfileID == "" {
		return empty, labruntime.Errorf(labruntime.CodeLabNotFound, "route lab not found")
	}
	if lab.Namespace != namespace || lab.Topology != control.TopologyDoubleHop || lab.State != control.LabTunnelConfigured {
		return empty, labruntime.Errorf(labruntime.CodeStateUncertain, "route lab identity or state mismatch")
	}
	trust := control.ReservationContext{Profile: profile, Binding: binding, Runtime: rt, Helper: info, Lab: lab,
		RuntimeStateDir: s.DataDir}
	calls := boundedRouteCalls{LeasePreparationTransport: transport, route: route, bounds: bounds}
	report, err := authority.ValidateMonitoredRoute(s.Ctx, calls, keys, trust)
	return report, ReservationError(err)
}

// RouteMonitorStatus is an observation across the journal and helper, not a traffic capability.
type RouteMonitorStatus struct {
	AuthorityID       string                    `json:"authority_id"`
	Reservation       control.EgressReservation `json:"reservation"`
	Lease             control.LabLeaseInfo      `json:"lease"`
	ReadAt            time.Time                 `json:"read_at"`
	ActivationAllowed bool                      `json:"activation_allowed"`
	NetworkReady      bool                      `json:"network_ready"`
}

func (s *Session) ReadRouteMonitorStatus(reservationID string) (RouteMonitorStatus, error) {
	var empty RouteMonitorStatus
	authority, _, err := s.OpenReservationAuthority()
	if err != nil {
		return empty, err
	}
	hold, err := authority.Lookup(reservationID)
	if err != nil {
		return empty, ReservationError(err)
	}
	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return empty, err
	}
	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return empty, err
	}
	if err := RequireSigningRuntime(rt, info); err != nil {
		return empty, err
	}
	owner := hold.Owner
	if rt.ID != owner.RuntimeID || info.HelperID != owner.HelperEpoch || info.PublicKeySHA256 != hold.PublicKeySHA256 ||
		info.Interface < control.LabRouteMonitorInterface {
		return empty, labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "the reservation's original route helper is required")
	}
	binding, bound := state.Binding(owner.ProfileID)
	if !bound || binding.RuntimeID != owner.RuntimeID || binding.Namespace != owner.Namespace || binding.HelperEpoch != owner.HelperEpoch {
		return empty, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "reservation binding changed")
	}
	transport := s.Provider.Transport()
	lease, err := transport.LeaseInfo(s.Ctx, owner.ProfileID, owner.Namespace)
	if err != nil {
		return empty, err
	}
	readAt := time.Now().UTC()
	if !lease.Valid() || lease.ProfileID != owner.ProfileID || lease.Namespace != owner.Namespace || lease.Topology != control.TopologyDoubleHop {
		return empty, labruntime.Errorf(labruntime.CodeStateUncertain, "invalid route lease snapshot")
	}
	if lease.Prepared && (lease.ReservationID != hold.ID || lease.AuthorityID != authority.Info().ID) {
		return empty, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "lease belongs to another reservation")
	}
	after, err := transport.HelperInfo(s.Ctx)
	if err != nil {
		return empty, err
	}
	if after != info {
		return empty, labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "helper changed during status read")
	}
	current, err := authority.Lookup(reservationID)
	if err != nil {
		return empty, ReservationError(err)
	}
	if current != hold {
		return empty, labruntime.Errorf(labruntime.CodeStateUncertain, "reservation changed during status read")
	}
	return RouteMonitorStatus{AuthorityID: authority.Info().ID, Reservation: hold, Lease: lease, ReadAt: readAt}, nil
}
