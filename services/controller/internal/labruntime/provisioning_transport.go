package labruntime

import (
	"context"
	"encoding/json"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

// labAuthorizeCheckOp is the helper's dry-run verification: it consumes the nonce and runs nothing.
const labAuthorizeCheckOp = "AuthorizeCheck"

// ProvisioningCheckTransport stays apart from HelperTransport, so its fakes need no new method.
type ProvisioningCheckTransport interface {
	CheckProvisioningCapability(ctx context.Context, capability control.LabCapability) error
}

// CheckProvisioningCapability sends the capability on stdin only. It never retries: the helper may
// have consumed the nonce.
func (t *commandTransport) CheckProvisioningCapability(ctx context.Context, capability control.LabCapability) error {
	if capability.Claims.Intent != (control.LabIntent{Operation: control.LabProvisioningCheckOp}) {
		return Errorf(CodeInvalidRequest, "invalid provisioning check request")
	}

	payload, err := json.Marshal(capability)
	if err != nil {
		return err
	}
	defer clear(payload)

	_, err = t.run(ctx, labAuthorizeCheckOp, payload, "authorize-provisioning")

	return err
}
