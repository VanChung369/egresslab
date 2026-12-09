package labops

import (
	"context"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func RequireMonitoredConnectProfile(profile control.RoutingProfile) error {
	if !profile.DirectDoubleHop() || !profile.UniqueIPRequired || !profile.KillSwitchRequired ||
		profile.Status != control.ProfileUnconfigured || profile.TunnelID != "" {
		return labruntime.Errorf(CodeRouteUnsupported, "strict double-hop profile required")
	}
	return nil
}

// MonitoredConnectTimings bound a monitored connect's steps as Single-hop Connect bounds its own.
type MonitoredConnectTimings struct {
	Read     time.Duration // each helper read
	Step     time.Duration // each other helper change
	Probe    time.Duration // the route probe
	BusyWait time.Duration // a create or connect refused with LAB_BUSY is asked again this long
	BusyGap  time.Duration

	Limit      time.Duration // the whole connect once the binding is held, every attempt included
	Attempts   int           // routes built while the route probe faults the route
	AttemptGap time.Duration
}

// ConnectMonitoredRoute builds a strict Double-hop route and prepares its monitored reservation.
func (s *Session) ConnectMonitoredRoute(profileID, runtimeID string, timings MonitoredConnectTimings,
	step func(string, bool) error) (control.RouteValidationReport, error) {
	var empty control.RouteValidationReport
	if s.Ctx == nil || step == nil || !control.ValidProfileID(profileID) || !control.ValidRuntimeID(runtimeID) ||
		timings.Read <= 0 || timings.Step <= 0 {
		return empty, control.ErrValidation
	}
	if err := step("validate", false); err != nil {
		return empty, err
	}
	unlock, err := s.LockBinding(s.Ctx, profileID, s.longBindingWait())
	if err != nil {
		return empty, err
	}
	defer unlock()
	if timings.Limit > 0 {
		limited, cancel := context.WithTimeout(s.Ctx, timings.Limit)
		defer cancel()
		bounded := *s
		bounded.Ctx = limited
		s = &bounded
	}

	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return empty, err
	}
	if err := RequireMonitoredConnectProfile(profile); err != nil {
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
	if err := s.within(timings.Read, func(read *Session) (err error) {
		rt, info, err = read.CurrentRuntime(state)
		return err
	}); err != nil {
		return empty, err
	}
	if err := RequireSigningRuntime(rt, info); err != nil {
		return empty, err
	}
	if rt.ID != runtimeID {
		return empty, labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "selected runtime does not match the trusted runtime")
	}
	if info.Interface < control.LabRouteMonitorInterface {
		return empty, labruntime.Errorf(labruntime.CodeOperationDisabled, "helper does not support monitored double-hop leases")
	}
	if binding, bound := state.Binding(profileID); bound && binding.RuntimeID != runtimeID {
		return empty, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "profile is bound to another runtime")
	}
	transport := s.Provider.Transport()
	if _, ok := transport.(labruntime.RouteTransport); !ok {
		return empty, labruntime.Errorf(CodeRouteUnsupported, "runtime lacks route construction support")
	}
	if _, ok := transport.(control.RouteReservationTransport); !ok {
		return empty, labruntime.Errorf(CodeRouteUnsupported, "runtime lacks combined route verification")
	}
	authority, _, err := s.OpenReservationAuthority()
	if err != nil {
		return empty, err
	}
	if authority.Info().PublicKeySHA256 != info.PublicKeySHA256 {
		return empty, ReservationError(control.ErrReservationAuthorityMismatch)
	}
	holds, err := authority.List()
	if err != nil {
		return empty, ReservationError(err)
	}
	for _, hold := range holds {
		if hold.Owner.ProfileID == profileID {
			return empty, ReservationError(control.ErrReservationProfileHeld)
		}
	}

	op := *s
	op.ExpectHelper = info.HelperID
	op.expectRouteRuntime = rt.ID
	op.expectRouteKey = rt.PublicKeySHA256
	op.expectRouteInterface = control.LabRouteMonitorInterface

	if err := step("read_stage", false); err != nil {
		return empty, err
	}
	var entry, exit control.LabStageInfo
	if err := op.within(timings.Read, func(read *Session) (err error) {
		entry, err = read.RouteStageInfo(profileID, control.RouteStageRoleEntry)
		return err
	}); err != nil {
		return empty, err
	}
	if err := op.within(timings.Read, func(read *Session) (err error) {
		exit, err = read.RouteStageInfo(profileID, control.RouteStageRoleExit)
		return err
	}); err != nil {
		return empty, err
	}
	if !entry.Valid() || !exit.Valid() || !entry.Compatible || !exit.Compatible ||
		entry.ProfileID != profileID || exit.ProfileID != profileID ||
		entry.Role != control.RouteStageRoleEntry || exit.Role != control.RouteStageRoleExit || entry.StageID == exit.StageID {
		return empty, labruntime.Errorf(labruntime.CodeStageNotFound, "both compatible route stages are required")
	}
	for attempt := 1; ; attempt++ {
		report, namespace, faulted, err := op.monitoredRouteAttempt(profileID, entry, exit, timings, step)
		if err == nil || !faulted || attempt >= timings.Attempts || op.Ctx.Err() != nil {
			return report, err
		}
		if err := op.dropFaultedRoute(profileID, namespace, timings, step); err != nil {
			return empty, err
		}
		if err := sleep(op.Ctx, timings.AttemptGap); err != nil {
			return empty, err
		}
	}
}

// monitoredRouteAttempt reports whether the route probe faulted the route it built: no hold was made.
func (s *Session) monitoredRouteAttempt(profileID string, entry, exit control.LabStageInfo, timings MonitoredConnectTimings,
	step func(string, bool) error) (control.RouteValidationReport, string, bool, error) {
	var empty control.RouteValidationReport
	if err := s.Ctx.Err(); err != nil {
		return empty, "", false, err
	}
	if err := step("create_lab", true); err != nil {
		return empty, "", false, err
	}
	var lab control.LabInfo
	if err := WhileLabBusy(s.Ctx, timings.BusyWait, timings.BusyGap, func() error {
		return s.within(timings.Step, func(create *Session) (err error) {
			lab, err = create.newLabLocked(profileID, false, true)
			return err
		})
	}); err != nil {
		return empty, "", false, err
	}
	if lab.ProfileID != profileID || !control.ValidLabNamespace(lab.Namespace) || lab.State != control.LabSealed || lab.Topology != "" {
		return empty, "", false, labruntime.Errorf(labruntime.CodeStateUncertain, "unexpected route lab receipt")
	}
	if err := s.Ctx.Err(); err != nil {
		return empty, lab.Namespace, false, err
	}
	if err := step("connect_tunnel", true); err != nil {
		return empty, lab.Namespace, false, err
	}
	var connected control.LabInfo
	if err := WhileLabBusy(s.Ctx, timings.BusyWait, timings.BusyGap, func() error {
		return s.within(timings.Step, func(connect *Session) (err error) {
			connected, err = connect.connectTunnel(profileID, lab.Namespace, entry.StageID, exit.StageID)
			return err
		})
	}); err != nil {
		return empty, lab.Namespace, false, err
	}
	if connected.ProfileID != profileID || connected.Namespace != lab.Namespace ||
		connected.Topology != control.TopologyDoubleHop || connected.State != control.LabTunnelConfigured {
		return empty, lab.Namespace, false, labruntime.Errorf(labruntime.CodeStateUncertain, "unexpected connected route receipt")
	}
	if err := s.Ctx.Err(); err != nil {
		return empty, lab.Namespace, false, err
	}
	if err := step("reserve_ip", true); err != nil {
		return empty, lab.Namespace, false, err
	}
	faulted := false
	report, err := s.prepareMonitoredRouteLocked(profileID, lab.Namespace,
		callBounds{read: timings.Read, step: timings.Step, probe: timings.Probe, faulted: &faulted})
	return report, lab.Namespace, faulted, err
}

// dropFaultedRoute deletes the lab of an attempt whose probe faulted it, as Disconnect would.
func (s *Session) dropFaultedRoute(profileID, namespace string, timings MonitoredConnectTimings,
	step func(string, bool) error) error {
	authority, _, err := s.OpenReservationAuthority()
	if err != nil {
		return err
	}
	holds, err := authority.List()
	if err != nil {
		return ReservationError(err)
	}
	for _, hold := range holds {
		if hold.Owner.ProfileID == profileID {
			return ReservationError(control.ErrReservationProfileHeld)
		}
	}
	if err := step("delete_lab", true); err != nil {
		return err
	}
	var deleted control.LabInfo
	if err := WhileLabBusy(s.Ctx, timings.BusyWait, timings.BusyGap, func() error {
		return s.within(timings.Step, func(remove *Session) (err error) {
			deleted, err = remove.existingLabLocked(profileID, namespace, "delete-lab")
			return err
		})
	}); err != nil {
		return err
	}
	if deleted.ProfileID != profileID || deleted.Namespace != namespace || deleted.State != control.LabDeleted {
		return labruntime.Errorf(labruntime.CodeStateUncertain, "unexpected route lab delete receipt")
	}
	return nil
}
