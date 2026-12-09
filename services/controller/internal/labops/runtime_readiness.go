package labops

import (
	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

var ReadinessInterfaces = []int{control.LabRouteInterface, control.LabRouteTrafficInterface}

// RuntimeReadiness reports unsigned helper metadata that matched this controller's key and the
// expected runtime. It is not cryptographic authentication of the helper.
type RuntimeReadiness struct {
	RuntimeID        string `json:"runtime_id"`
	HelperID         string `json:"helper_id"`
	PublicKeySHA256  string `json:"public_key_sha256"`
	Interface        int    `json:"interface"`
	Provider         string `json:"provider"`
	Target           string `json:"target"`
	IdentityVerified bool   `json:"identity_verified"`
	PolicyVerified   bool   `json:"policy_verified"`
	InventoryEmpty   bool   `json:"inventory_empty"`
	ReadyForTrust    bool   `json:"ready_for_trust"`
}

func ValidReadinessInterface(level int) bool {
	for _, allowed := range ReadinessInterfaces {
		if level == allowed {
			return true
		}
	}

	return false
}

func readinessPolicy(policy string) bool {
	return policy == control.LabMultiProbeV2Op || policy == control.LabRouteProbeOp
}

func (s *Session) VerifyRuntimeReadiness(expectedRuntimeID string, minInterface int) (RuntimeReadiness, error) {
	if !control.ValidRuntimeID(expectedRuntimeID) {
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeInvalidRequest, "invalid runtime ID")
	}

	if !ValidReadinessInterface(minInterface) {
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeInvalidRequest,
			"the minimum interface must be one of the double-hop levels")
	}

	if s.defaultWSL() {
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeInvalidRequest,
			"runtime readiness needs -wsl-distro: the default WSL distribution can change")
	}

	transport := s.Provider.Transport()

	info, err := transport.HelperInfo(s.Ctx)
	if err != nil {
		return RuntimeReadiness{}, err
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return RuntimeReadiness{}, err
	}

	public, err := keys.PublicKey()
	if err != nil {
		return RuntimeReadiness{}, err
	}

	fingerprint := control.LabPublicKeySHA256(public)

	switch {
	case !info.Valid() || !info.AuthorizationConfigured:
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper reports no valid authorized identity")
	case info.RuntimeID != expectedRuntimeID:
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper reports a different runtime ID")
	case info.PublicKeySHA256 != fingerprint:
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper does not hold this controller's public key")
	case info.Interface < minInterface:
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeOperationDisabled,
			"the helper interface is below the required level")
	}

	policy, err := transport.MultiProbePolicy(s.Ctx)
	if err != nil {
		return RuntimeReadiness{}, err
	}

	if !policy.Matches(info) || !readinessPolicy(policy.Policy) {
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper policy does not match its identity")
	}

	labs, err := transport.ListLabs(s.Ctx)
	if err != nil {
		return RuntimeReadiness{}, err
	}

	if len(labs) != 0 {
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeLabExists,
			"the runtime already holds labs; readiness needs an empty inventory")
	}

	again, err := transport.HelperInfo(s.Ctx)
	if err != nil {
		return RuntimeReadiness{}, err
	}

	if again != info {
		return RuntimeReadiness{}, labruntime.Errorf(labruntime.CodeStateUncertain,
			"the helper changed during verification; check again")
	}

	return RuntimeReadiness{
		RuntimeID:        info.RuntimeID,
		HelperID:         info.HelperID,
		PublicKeySHA256:  info.PublicKeySHA256,
		Interface:        info.Interface,
		Provider:         s.Provider.Kind(),
		Target:           s.Provider.Target(),
		IdentityVerified: true,
		PolicyVerified:   true,
		InventoryEmpty:   true,
		ReadyForTrust:    true,
	}, nil
}

// TrustReadyRuntime trusts exactly the identity its own readiness check returned.
func (s *Session) TrustReadyRuntime(expectedRuntimeID string, minInterface int) (control.TrustedRuntime, error) {
	ready, err := s.VerifyRuntimeReadiness(expectedRuntimeID, minInterface)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	return s.storeTrustedRuntime(control.TrustedRuntime{
		ID:              ready.RuntimeID,
		Provider:        ready.Provider,
		Target:          ready.Target,
		PublicKeySHA256: ready.PublicKeySHA256,
		TrustedAt:       s.Now().UTC(),
	})
}
