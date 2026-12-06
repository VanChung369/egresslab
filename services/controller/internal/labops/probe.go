package labops

import (
	"fmt"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// ProbeEgress signs only for the profile's own tunnel in the current helper process. Its result is
// returned only: it is not stored, activates no lease and changes no binding. Nothing is retried.
func (s *Session) ProbeEgress(profileID, namespace string) (control.LabProbeInfo, error) {
	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return control.LabProbeInfo{}, err
	}

	if err := RequireSingleHop(profile); err != nil {
		return control.LabProbeInfo{}, err
	}

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return control.LabProbeInfo{}, err
	}

	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return control.LabProbeInfo{}, err
	}

	if err := RequireSigningRuntime(rt, info); err != nil {
		return control.LabProbeInfo{}, err
	}

	binding, bound := state.Binding(profileID)
	if !bound || binding.RuntimeID != rt.ID || binding.Namespace != namespace || binding.HelperEpoch != info.HelperID {
		return control.LabProbeInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "missing or stale lab binding")
	}

	transport := s.Provider.Transport()

	labs, err := transport.ListLabs(s.Ctx)
	if err != nil {
		return control.LabProbeInfo{}, err
	}

	var lab control.LabInfo

	for _, item := range labs {
		if item.ProfileID == profileID {
			lab = item
			break
		}
	}

	switch {
	case lab.ProfileID == "":
		return control.LabProbeInfo{}, labruntime.Errorf(labruntime.CodeLabNotFound, "helper has no lab for this profile")
	case lab.Namespace != namespace:
		return control.LabProbeInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
			"helper returned a different namespace")
	case lab.State != control.LabTunnelConfigured:
		return control.LabProbeInfo{}, labruntime.Errorf(labruntime.CodeLabFaulted, "probe requires a configured tunnel")
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return control.LabProbeInfo{}, err
	}

	capability, err := control.MintPermitProbe(keys, profile, binding, info, lab, s.Now())
	if err != nil {
		return control.LabProbeInfo{}, err
	}

	result, err := transport.ProbeEgress(s.Ctx, profileID, namespace, capability)
	if err != nil {
		switch labruntime.ErrorCode(err) {
		case labruntime.CodeRuntimeUnavailable, labruntime.CodeInternal, labruntime.CodeStateUncertain:
			return control.LabProbeInfo{}, labruntime.Errorf(labruntime.CodeStateUncertain,
				fmt.Sprintf("PermitProbe result uncertain; inspect list-labs: %v", err))
		}

		return control.LabProbeInfo{}, err
	}

	if !result.ValidFor(profileID, namespace, time.Unix(capability.Claims.IssuedAt, 0), s.Now()) {
		return control.LabProbeInfo{}, labruntime.Errorf(labruntime.CodeStateUncertain,
			"probe observation rejected (stale, foreign or clock skew); inspect list-labs")
	}

	return result, nil
}

// ProbeEgressMulti signs only for the generation the current helper reports for the profile's own
// tunnel. Its result is returned only: no profile, binding, routing or lease state changes. Nothing
// is retried, and nothing falls back to PermitMultiProbeV1 or PermitProbe.
func (s *Session) ProbeEgressMulti(profileID, namespace string) (control.LabMultiProbeInfo, error) {
	profile, err := LoadProfile(s.DataDir, profileID)
	if err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	if err := RequireSingleHop(profile); err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	rt, info, err := s.CurrentRuntime(state)
	if err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	if err := RequireSigningRuntime(rt, info); err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	binding, bound := state.Binding(profileID)
	if !bound || binding.RuntimeID != rt.ID || binding.Namespace != namespace || binding.HelperEpoch != info.HelperID {
		return control.LabMultiProbeInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
			"missing or stale lab binding")
	}

	transport := s.Provider.Transport()

	labs, err := transport.ListLabs(s.Ctx)
	if err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	var lab control.LabInfo

	for _, item := range labs {
		if item.ProfileID == profileID {
			lab = item
			break
		}
	}

	switch {
	case lab.ProfileID == "":
		return control.LabMultiProbeInfo{}, labruntime.Errorf(labruntime.CodeLabNotFound,
			"helper has no lab for this profile")
	case lab.Namespace != namespace:
		return control.LabMultiProbeInfo{}, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
			"helper returned a different namespace")
	case lab.State != control.LabTunnelConfigured:
		return control.LabMultiProbeInfo{}, labruntime.Errorf(labruntime.CodeLabFaulted,
			"multi-source probe requires a configured tunnel")
	}

	// Read right before signing, never reused: a reconnect makes a new generation.
	target, err := transport.MultiProbeTarget(s.Ctx, profileID, namespace)
	if err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	if !target.Matches(info, binding) || target.RuntimeID != rt.ID || target.PublicKeySHA256 != rt.PublicKeySHA256 {
		return control.LabMultiProbeInfo{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"multi-source target identity mismatch")
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	capability, err := control.MintPermitMultiProbeV2(keys, profile, binding, info, lab, target, s.Now())
	if err != nil {
		return control.LabMultiProbeInfo{}, err
	}

	issuedAt := time.Unix(capability.Claims.IssuedAt, 0)
	sentAt := s.Now()

	// The helper checks expiry again; this only avoids sending a capability already dead here.
	if sentAt.Before(issuedAt) || sentAt.Unix() >= capability.Claims.NotAfter {
		return control.LabMultiProbeInfo{}, labruntime.Errorf(labruntime.CodeAuthorizationDenied,
			"capability expired before submission")
	}

	result, err := transport.ProbeEgressMulti(s.Ctx, profileID, namespace, capability)
	receivedAt := s.Now()

	if err != nil {
		switch labruntime.ErrorCode(err) {
		case labruntime.CodeRuntimeUnavailable, labruntime.CodeInternal, labruntime.CodeStateUncertain:
			return control.LabMultiProbeInfo{}, labruntime.Errorf(labruntime.CodeStateUncertain,
				fmt.Sprintf("PermitMultiProbeV2 result uncertain; inspect list-labs: %v", err))
		}

		return control.LabMultiProbeInfo{}, err
	}

	// A refusal here does not mean the helper rolled the tunnel back: it may still be configured.
	if !result.ValidForCapability(capability, sentAt, receivedAt) {
		return control.LabMultiProbeInfo{}, labruntime.Errorf(labruntime.CodeStateUncertain,
			"generation-bound evidence rejected (foreign, stale or clock skew); inspect list-labs")
	}

	return result, nil
}
