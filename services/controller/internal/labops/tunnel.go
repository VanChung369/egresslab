package labops

import (
	"fmt"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func (s *Session) StageInfo(profileID string) (control.LabStageInfo, error) {
	return s.stageInfo(profileID, "")
}

func (s *Session) RouteStageInfo(profileID, role string) (control.LabStageInfo, error) {
	if !control.ValidRouteStageRole(role) {
		return control.LabStageInfo{}, labruntime.Errorf(labruntime.CodeInvalidRequest, "invalid route stage role")
	}
	return s.stageInfo(profileID, role)
}

func (s *Session) stageInfo(profileID, role string) (control.LabStageInfo, error) {
	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return control.LabStageInfo{}, err
	}
	if role != "" {
		if err := requireRequestedTopology(profile, true); err != nil {
			return control.LabStageInfo{}, err
		}
	}

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return control.LabStageInfo{}, err
	}

	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return control.LabStageInfo{}, err
	}

	if err := RequireSigningRuntime(rt, info); err != nil {
		return control.LabStageInfo{}, err
	}

	if binding, bound := state.Binding(profileID); bound && binding.RuntimeID != rt.ID {
		return control.LabStageInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "profile belongs to another runtime")
	}

	transport := s.Provider.Transport()
	if role == "" {
		return transport.StageInfo(s.Ctx, profileID)
	}
	route, err := routeTransport(transport, info)
	if err != nil {
		return control.LabStageInfo{}, err
	}
	return route.RouteStageInfo(s.Ctx, profileID, role)
}

// StageConfig refuses while the profile has a lab there or is bound to another runtime. The helper
// checks the config; nothing here reads it. It never retries.
func (s *Session) StageConfig(profileID string, config []byte) (control.LabStageInfo, error) {
	return s.stageConfig(profileID, "", config)
}

func (s *Session) StageRouteConfig(profileID, role string, config []byte) (control.LabStageInfo, error) {
	if !control.ValidRouteStageRole(role) {
		return control.LabStageInfo{}, labruntime.Errorf(labruntime.CodeInvalidRequest, "invalid route stage role")
	}
	return s.stageConfig(profileID, role, config)
}

func (s *Session) stageConfig(profileID, role string, config []byte) (control.LabStageInfo, error) {
	// Read the topology under the same lock as profile edits and creation of a lab.
	unlock, err := s.LockBinding(s.Ctx, profileID, s.bindingWait())
	if err != nil {
		return control.LabStageInfo{}, err
	}
	defer unlock()

	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return control.LabStageInfo{}, err
	}

	if err := requireRequestedTopology(profile, role != ""); err != nil {
		return control.LabStageInfo{}, err
	}

	if len(config) == 0 || len(config) > control.MaxWireGuardConfigBytes {
		return control.LabStageInfo{}, labruntime.Errorf(labruntime.CodeInvalidRequest, "WireGuard config missing or larger than 16 KiB")
	}

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return control.LabStageInfo{}, err
	}

	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return control.LabStageInfo{}, err
	}

	if err := RequireSigningRuntime(rt, info); err != nil {
		return control.LabStageInfo{}, err
	}

	if info.Interface < control.LabStageConfigInterface {
		return control.LabStageInfo{}, labruntime.Errorf(labruntime.CodeOperationDisabled,
			"the runtime's helper predates WireGuard import; reinstall the runtime")
	}

	if binding, bound := state.Binding(profile.ID); bound {
		if binding.RuntimeID != rt.ID {
			return control.LabStageInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
				fmt.Sprintf("profile is bound to runtime %s", binding.RuntimeID))
		}

		if binding.Namespace != "" && binding.HelperEpoch == info.HelperID {
			return control.LabStageInfo{}, labruntime.Errorf(labruntime.CodeLabExists,
				fmt.Sprintf("profile has lab %s; delete it first", binding.Namespace))
		}
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return control.LabStageInfo{}, err
	}
	if role != "" {
		route, err := routeTransport(s.Provider.Transport(), info)
		if err != nil {
			return control.LabStageInfo{}, err
		}
		capability, err := control.MintRouteStageConfig(keys, profile, role, config, info, s.Now())
		if err != nil {
			return control.LabStageInfo{}, err
		}
		return route.StageRouteConfig(s.Ctx, profile.ID, role, config, capability)
	}

	capability, err := control.MintStageConfig(keys, profile, config, info, s.Now())
	if err != nil {
		return control.LabStageInfo{}, err
	}

	return s.Provider.Transport().StageConfig(s.Ctx, profile.ID, config, capability)
}

// ConnectTunnel signs a ConnectTunnel only for the profile's own lab in the current helper
// process, and only for the vault's current, compatible stage. It never retries.
func (s *Session) ConnectTunnel(profileID, namespace, stageID string) (control.LabInfo, error) {
	return s.connectWithBindingLock(profileID, namespace, stageID, "")
}

func (s *Session) ConnectRoute(profileID, namespace, entryID, exitID string) (control.LabInfo, error) {
	if !control.ValidStageID(entryID) || !control.ValidStageID(exitID) || entryID == exitID {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeInvalidRequest, "invalid route stage pair")
	}
	return s.connectWithBindingLock(profileID, namespace, entryID, exitID)
}

func (s *Session) connectWithBindingLock(profileID, namespace, stageID, exitID string) (control.LabInfo, error) {
	unlock, err := s.LockBinding(s.Ctx, profileID, s.bindingWait())
	if err != nil {
		return control.LabInfo{}, err
	}
	defer unlock()
	return s.connectTunnel(profileID, namespace, stageID, exitID)
}

func (s *Session) connectTunnel(profileID, namespace, stageID, exitID string) (control.LabInfo, error) {
	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return control.LabInfo{}, err
	}

	if err := requireRequestedTopology(profile, exitID != ""); err != nil {
		return control.LabInfo{}, err
	}

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return control.LabInfo{}, err
	}

	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return control.LabInfo{}, err
	}

	if err := RequireSigningRuntime(rt, info); err != nil {
		return control.LabInfo{}, err
	}

	binding, bound := state.Binding(profileID)
	if !bound || binding.RuntimeID != rt.ID || binding.Namespace != namespace || binding.HelperEpoch != info.HelperID {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
			"missing or stale lab binding; inspect list-labs and verify-lab")
	}

	transport := s.Provider.Transport()
	if exitID != "" {
		route, err := routeTransport(transport, info)
		if err != nil {
			return control.LabInfo{}, err
		}
		return s.connectRoute(transport, route, profile, binding, info, stageID, exitID)
	}

	// The operator names the stage, and it must still be the current one.
	stage, err := transport.StageInfo(s.Ctx, profileID)
	if err != nil {
		return control.LabInfo{}, err
	}

	if stage.StageID != stageID {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeStageNotFound, "selected WireGuard stage is no longer current")
	}

	// The helper would fault the lab on an incompatible config, so it is refused here.
	if !stage.Compatible {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeInvalidRequest,
			"WireGuard stage is not compatible with the VPN runtime")
	}

	// The helper must still own the lab, sealed and without a tunnel; ConnectTunnel checks the
	// kernel again.
	lab, err := transport.VerifyLab(s.Ctx, profileID, namespace)
	if err != nil {
		return control.LabInfo{}, err
	}

	if lab.State != control.LabSealed {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeLabBusy, "lab already has a tunnel")
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return control.LabInfo{}, err
	}

	capability, err := control.MintConnectTunnel(keys, profile, binding, info, stage, s.Now())
	if err != nil {
		return control.LabInfo{}, err
	}

	connected, err := transport.ConnectTunnel(s.Ctx, profileID, namespace, stageID, capability)
	return checkedConnectResult(connected, err, "ConnectTunnel")
}

func (s *Session) connectRoute(transport labruntime.HelperTransport, route labruntime.RouteTransport,
	profile control.RoutingProfile, binding control.RuntimeBinding, info control.LabHelperInfo, entryID, exitID string) (control.LabInfo, error) {
	entry, err := route.RouteStageInfo(s.Ctx, profile.ID, control.RouteStageRoleEntry)
	if err != nil {
		return control.LabInfo{}, err
	}
	exit, err := route.RouteStageInfo(s.Ctx, profile.ID, control.RouteStageRoleExit)
	if err != nil {
		return control.LabInfo{}, err
	}
	if entry.StageID != entryID || exit.StageID != exitID {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeStageNotFound, "selected route stages are no longer current")
	}
	lab, err := transport.VerifyLab(s.Ctx, profile.ID, binding.Namespace)
	if err != nil {
		return control.LabInfo{}, err
	}
	if lab.State != control.LabSealed {
		return control.LabInfo{}, labruntime.Errorf(labruntime.CodeLabBusy, "lab already has a tunnel")
	}
	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return control.LabInfo{}, err
	}
	capability, err := control.MintConnectRoute(keys, profile, binding, info, entry, exit, s.Now())
	if err != nil {
		return control.LabInfo{}, err
	}
	connected, err := route.ConnectRoute(s.Ctx, profile.ID, binding.Namespace, entryID, exitID, capability)
	return checkedConnectResult(connected, err, control.LabConnectRouteOp)
}

func checkedConnectResult(connected control.LabInfo, err error, operation string) (control.LabInfo, error) {
	if err != nil {
		switch labruntime.ErrorCode(err) {
		case labruntime.CodeRuntimeUnavailable, labruntime.CodeInternal, labruntime.CodeStateUncertain:
			return control.LabInfo{}, labruntime.Errorf(labruntime.CodeStateUncertain,
				fmt.Sprintf("%s result uncertain; inspect list-labs before retrying: %v", operation, err))
		}

		return control.LabInfo{}, err
	}

	// runtimes.json keeps ownership only; the tunnel state stays with the helper.
	return connected, nil
}

func requireRequestedTopology(profile control.RoutingProfile, doubleHop bool) error {
	if !doubleHop {
		return RequireSingleHop(profile)
	}
	if !profile.DirectDoubleHop() {
		return labruntime.Errorf(CodeRouteUnsupported, "operation requires a direct double-hop profile")
	}
	return nil
}

func routeTransport(transport labruntime.HelperTransport, info control.LabHelperInfo) (labruntime.RouteTransport, error) {
	route, ok := transport.(labruntime.RouteTransport)
	if !ok || info.Interface < control.LabRouteInterface {
		return nil, labruntime.Errorf(labruntime.CodeOperationDisabled, "the runtime does not support double-hop routes")
	}
	return route, nil
}
