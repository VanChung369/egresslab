package labops

import (
	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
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

func (r RuntimeReadiness) helperInfo() control.LabHelperInfo {
	return control.LabHelperInfo{AuthorizationConfigured: true, HelperID: r.HelperID, PublicKeySHA256: r.PublicKeySHA256,
		RuntimeID: r.RuntimeID, Interface: r.Interface}
}

func (s *Session) VerifyRuntimeReadiness(expectedRuntimeID string, minInterface int) (RuntimeReadiness, error) {
	ready, _, err := s.runtimeReadiness(expectedRuntimeID, minInterface)

	return ready, err
}

// runtimeReadiness also returns the keys it read, so a later signature needs no second read.
func (s *Session) runtimeReadiness(expectedRuntimeID string, minInterface int) (RuntimeReadiness, keystore.KeyStore, error) {
	if !control.ValidRuntimeID(expectedRuntimeID) {
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeInvalidRequest, "invalid runtime ID")
	}

	if !ValidReadinessInterface(minInterface) {
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeInvalidRequest,
			"the minimum interface must be one of the double-hop levels")
	}

	if s.defaultWSL() {
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeInvalidRequest,
			"runtime readiness needs -wsl-distro: the default WSL distribution can change")
	}

	transport := s.Provider.Transport()

	info, err := transport.HelperInfo(s.Ctx)
	if err != nil {
		return RuntimeReadiness{}, nil, err
	}

	keys, err := s.OpenKeys(s.DataDir)
	if err != nil {
		return RuntimeReadiness{}, nil, err
	}

	public, err := keys.PublicKey()
	if err != nil {
		return RuntimeReadiness{}, nil, err
	}

	fingerprint := control.LabPublicKeySHA256(public)

	switch {
	case !info.Valid() || !info.AuthorizationConfigured:
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper reports no valid authorized identity")
	case info.RuntimeID != expectedRuntimeID:
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper reports a different runtime ID")
	case info.PublicKeySHA256 != fingerprint:
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper does not hold this controller's public key")
	case info.Interface < minInterface:
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeOperationDisabled,
			"the helper interface is below the required level")
	}

	policy, err := transport.MultiProbePolicy(s.Ctx)
	if err != nil {
		return RuntimeReadiness{}, nil, err
	}

	if !policy.Matches(info) || !readinessPolicy(policy.Policy) {
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper policy does not match its identity")
	}

	labs, err := transport.ListLabs(s.Ctx)
	if err != nil {
		return RuntimeReadiness{}, nil, err
	}

	if len(labs) != 0 {
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeLabExists,
			"the runtime already holds labs; readiness needs an empty inventory")
	}

	again, err := transport.HelperInfo(s.Ctx)
	if err != nil {
		return RuntimeReadiness{}, nil, err
	}

	if again != info {
		return RuntimeReadiness{}, nil, labruntime.Errorf(labruntime.CodeStateUncertain,
			"the helper changed during verification; check again")
	}

	ready := RuntimeReadiness{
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
	}

	return ready, keys, nil
}

// TrustReadyRuntime trusts exactly the identity its own authorization check returned, once the
// inventory and the identity read the same again. It never falls back to the unsigned readiness.
func (s *Session) TrustReadyRuntime(expectedRuntimeID string, minInterface int) (control.TrustedRuntime, error) {
	authorized, err := s.VerifyRuntimeAuthorization(expectedRuntimeID, minInterface)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	transport := s.Provider.Transport()

	labs, err := transport.ListLabs(s.Ctx)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	if len(labs) != 0 {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeLabExists,
			"the runtime gained labs during the check; nothing was trusted")
	}

	current, err := transport.HelperInfo(s.Ctx)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	if current != authorized.helperInfo() {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeStateUncertain,
			"the helper changed during the check; nothing was trusted")
	}

	return s.storeTrustedRuntime(control.TrustedRuntime{
		ID:              authorized.RuntimeID,
		Provider:        authorized.Provider,
		Target:          authorized.Target,
		PublicKeySHA256: authorized.PublicKeySHA256,
		TrustedAt:       s.Now().UTC(),
	})
}
