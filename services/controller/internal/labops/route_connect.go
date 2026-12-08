package labops

import (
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

// ConnectMonitoredRoute builds a strict Double-hop route and prepares its monitored reservation.
func (s *Session) ConnectMonitoredRoute(profileID, runtimeID string, step func(string, bool) error) (control.RouteValidationReport, error) {
	var empty control.RouteValidationReport
	if s.Ctx == nil || step == nil || !control.ValidProfileID(profileID) || !control.ValidRuntimeID(runtimeID) {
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
	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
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
	entry, err := op.RouteStageInfo(profileID, control.RouteStageRoleEntry)
	if err != nil {
		return empty, err
	}
	exit, err := op.RouteStageInfo(profileID, control.RouteStageRoleExit)
	if err != nil {
		return empty, err
	}
	if !entry.Valid() || !exit.Valid() || !entry.Compatible || !exit.Compatible ||
		entry.ProfileID != profileID || exit.ProfileID != profileID ||
		entry.Role != control.RouteStageRoleEntry || exit.Role != control.RouteStageRoleExit || entry.StageID == exit.StageID {
		return empty, labruntime.Errorf(labruntime.CodeStageNotFound, "both compatible route stages are required")
	}
	if err := op.Ctx.Err(); err != nil {
		return empty, err
	}
	if err := step("create_lab", true); err != nil {
		return empty, err
	}
	lab, err := op.newLabLocked(profileID, false, true)
	if err != nil {
		return empty, err
	}
	if lab.ProfileID != profileID || !control.ValidLabNamespace(lab.Namespace) || lab.State != control.LabSealed || lab.Topology != "" {
		return empty, labruntime.Errorf(labruntime.CodeStateUncertain, "unexpected route lab receipt")
	}
	if err := op.Ctx.Err(); err != nil {
		return empty, err
	}
	if err := step("connect_tunnel", true); err != nil {
		return empty, err
	}
	connected, err := op.connectTunnel(profileID, lab.Namespace, entry.StageID, exit.StageID)
	if err != nil {
		return empty, err
	}
	if connected.ProfileID != profileID || connected.Namespace != lab.Namespace ||
		connected.Topology != control.TopologyDoubleHop || connected.State != control.LabTunnelConfigured {
		return empty, labruntime.Errorf(labruntime.CodeStateUncertain, "unexpected connected route receipt")
	}
	if err := op.Ctx.Err(); err != nil {
		return empty, err
	}
	if err := step("reserve_ip", true); err != nil {
		return empty, err
	}
	return op.prepareMonitoredRouteLocked(profileID, lab.Namespace)
}
