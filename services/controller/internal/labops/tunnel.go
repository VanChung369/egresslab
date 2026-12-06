package labops

import (
	"fmt"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func (s *Session) StageInfo(profileID string) (control.LabStageInfo, error) {
	if _, err := LoadProfile(s.DataDir, profileID); err != nil {
		return control.LabStageInfo{}, err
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

	return s.Provider.Transport().StageInfo(s.Ctx, profileID)
}

// StageConfig refuses while the profile has a lab there or is bound to another runtime. The helper
// checks the config; nothing here reads it. It never retries.
func (s *Session) StageConfig(profileID string, config []byte) (control.LabStageInfo, error) {
	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return control.LabStageInfo{}, err
	}

	if err := RequireSingleHop(profile); err != nil {
		return control.LabStageInfo{}, err
	}

	if len(config) == 0 || len(config) > control.MaxWireGuardConfigBytes {
		return control.LabStageInfo{}, labruntime.Errorf(labruntime.CodeInvalidRequest, "WireGuard config missing or larger than 16 KiB")
	}

	// A create-lab of this profile waits until the stage is written.
	unlock, err := s.LockBinding(s.Ctx, profile.ID, s.bindingWait())
	if err != nil {
		return control.LabStageInfo{}, err
	}
	defer unlock()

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

	capability, err := control.MintStageConfig(keys, profile, config, info, s.Now())
	if err != nil {
		return control.LabStageInfo{}, err
	}

	return s.Provider.Transport().StageConfig(s.Ctx, profile.ID, config, capability)
}

// ConnectTunnel signs a ConnectTunnel only for the profile's own lab in the current helper
// process, and only for the vault's current, compatible stage. It never retries.
func (s *Session) ConnectTunnel(profileID, namespace, stageID string) (control.LabInfo, error) {
	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return control.LabInfo{}, err
	}

	if err := RequireSingleHop(profile); err != nil {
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
	if err != nil {
		switch labruntime.ErrorCode(err) {
		case labruntime.CodeRuntimeUnavailable, labruntime.CodeInternal, labruntime.CodeStateUncertain:
			return control.LabInfo{}, labruntime.Errorf(labruntime.CodeStateUncertain,
				fmt.Sprintf("ConnectTunnel result uncertain; inspect list-labs before retrying: %v", err))
		}

		return control.LabInfo{}, err
	}

	// runtimes.json keeps ownership only; the tunnel state stays with the helper.
	return connected, nil
}
