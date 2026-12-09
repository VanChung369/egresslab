package labops

import (
	"fmt"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type RuntimeStatusReport struct {
	labruntime.Status
	Capabilities *labruntime.Capabilities `json:"capabilities,omitempty"`
}

func (s *Session) RuntimeStatus() (RuntimeStatusReport, error) {
	status, err := s.Provider.Status(s.Ctx)
	if err != nil {
		return RuntimeStatusReport{}, err
	}

	report := RuntimeStatusReport{Status: status}

	if status.Reachable {
		caps, err := s.Provider.Capabilities(s.Ctx)
		if err != nil {
			return RuntimeStatusReport{}, err
		}
		report.Capabilities = &caps
	}

	return report, nil
}

const wslProvider = "wsl"

func (s *Session) defaultWSL() bool {
	return s.Provider.Kind() == wslProvider && s.Provider.Target() == ""
}

func (s *Session) TrustRuntime() (control.TrustedRuntime, error) {
	if s.defaultWSL() {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeInvalidRequest,
			"trust-runtime needs -wsl-distro: the default WSL distribution can change")
	}

	info, err := s.Provider.Transport().HelperInfo(s.Ctx)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	public, err := keys.PublicKey()
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	fingerprint := control.LabPublicKeySHA256(public)

	if !info.AuthorizationConfigured || info.PublicKeySHA256 != fingerprint {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper does not hold this controller's public key")
	}

	if info.RuntimeID == "" {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper reports no runtime ID (it needs /etc/machine-id)")
	}

	return s.storeTrustedRuntime(control.TrustedRuntime{
		ID:              info.RuntimeID,
		Provider:        s.Provider.Kind(),
		Target:          s.Provider.Target(),
		PublicKeySHA256: fingerprint,
		TrustedAt:       s.Now().UTC(),
	})
}

func (s *Session) storeTrustedRuntime(rt control.TrustedRuntime) (control.TrustedRuntime, error) {
	state, err := control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
		if err := state.Trust(rt); err != nil {
			return labruntime.Errorf(labruntime.CodeRuntimeUntrusted, err.Error())
		}

		return nil
	})
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	trusted, _ := state.RuntimeFor(rt.Provider, rt.Target)

	return trusted, nil
}

// CodeRuntimeInUse: a profile is still bound to the runtime.
const CodeRuntimeInUse = "RUNTIME_IN_USE"

func (s *Session) UntrustUnusedRuntime(id string) (*control.RuntimeState, error) {
	return control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
		for _, b := range state.Bindings {
			if b.RuntimeID == id {
				return labruntime.Errorf(CodeRuntimeInUse, fmt.Sprintf("profile %s is bound to the runtime; unbind it first", b.ProfileID))
			}
		}

		if err := state.Untrust(id); err != nil {
			return labruntime.Errorf(labruntime.CodeRuntimeUntrusted, err.Error())
		}

		return nil
	})
}

func (s *Session) UntrustRuntime(id string) (*control.RuntimeState, error) {
	return control.UpdateRuntimeState(s.DataDir, func(state *control.RuntimeState) error {
		if err := state.Untrust(id); err != nil {
			return labruntime.Errorf(labruntime.CodeInvalidRequest, err.Error())
		}

		return nil
	})
}
