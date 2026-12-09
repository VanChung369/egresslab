package labops

import (
	"fmt"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// RuntimeAuthorization adds that the helper reported accepting a capability this controller signed.
// The helper signs nothing back, so it is still not mutual authentication.
type RuntimeAuthorization struct {
	RuntimeReadiness

	CapabilityVerified bool `json:"capability_verified"`
}

// VerifyRuntimeAuthorization writes nothing. The helper consumes the check's nonce, so it is never
// retried.
func (s *Session) VerifyRuntimeAuthorization(expectedRuntimeID string, minInterface int) (RuntimeAuthorization, error) {
	ready, keys, err := s.runtimeReadiness(expectedRuntimeID, minInterface)
	if err != nil {
		return RuntimeAuthorization{}, err
	}

	transport := s.Provider.Transport()

	checker, ok := transport.(labruntime.ProvisioningCheckTransport)
	if !ok {
		return RuntimeAuthorization{}, fmt.Errorf("signed provisioning check: %w", labruntime.ErrNotImplemented)
	}

	info := ready.helperInfo()

	capability, err := control.MintProvisioningCheck(keys, info, s.Now())
	if err != nil {
		return RuntimeAuthorization{}, err
	}

	if err := checker.CheckProvisioningCapability(s.Ctx, capability); err != nil {
		return RuntimeAuthorization{}, err
	}

	current, err := transport.HelperInfo(s.Ctx)
	if err != nil {
		return RuntimeAuthorization{}, err
	}

	if current != info {
		return RuntimeAuthorization{}, labruntime.Errorf(labruntime.CodeStateUncertain,
			"the helper changed during the authorization check; check again")
	}

	return RuntimeAuthorization{RuntimeReadiness: ready, CapabilityVerified: true}, nil
}
