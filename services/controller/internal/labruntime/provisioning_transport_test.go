package labruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func fakeAuthorizeProvisioning(mode string, args []string, respond func(string, string), fail func(string), lab func(string) string) {
	data, err := io.ReadAll(os.Stdin)
	var capability control.LabCapability
	if err != nil || len(args) != 1 || json.Unmarshal(data, &capability) != nil ||
		capability.Claims.Intent != (control.LabIntent{Operation: control.LabProvisioningCheckOp}) ||
		capability.Signature != "signature" {
		fail("invalid capability input")
	}

	switch mode {
	case "authorize-old-helperctl":
		fail("usage: egresslab-helperctl ping|helper-info|helper-interface|recover-scan|list-labs|multi-probe-policy")
	case "authorize-network-ready":
		fmt.Print("{\"version\": 1, \"operation\": \"AuthorizeCheck\", \"ok\": true, \"network_ready\": true}\n")
		os.Exit(0)
	case "authorize-wrong-operation":
		respond("CreateLab", "")
	case "authorize-lab":
		respond("AuthorizeCheck", lab(control.LabSealed))
	case "authorize-lease":
		respond("AuthorizeCheck", ",\n  \"lease\": {}")
	case "authorize-prepared-lease":
		respond("AuthorizeCheck", ",\n  \"prepared_lease\": {}")
	case "authorize-helper-info":
		respond("AuthorizeCheck", fmt.Sprintf(",\n  \"helper_info\": {\"authorization_configured\": true, \"helper_id\": %q, \"public_key_sha256\": %q}",
			testHelperID, testFingerprint))
	}

	respond("AuthorizeCheck", "")
}

func provisioningCapability() control.LabCapability {
	return control.LabCapability{
		Claims: control.LabClaims{Version: 1, Intent: control.LabIntent{Operation: control.LabProvisioningCheckOp},
			HelperID: testHelperID, Nonce: transportTestNonce},
		Signature: "signature",
	}
}

func TestCheckProvisioningCapability(t *testing.T) {
	ctx := context.Background()
	launcher := &fakeLauncher{mode: "ok"}

	checker, ok := newCommandProvider(launcher).Transport().(ProvisioningCheckTransport)
	if !ok {
		t.Fatal("the command transport cannot run a provisioning check")
	}

	if err := checker.CheckProvisioningCapability(ctx, provisioningCapability()); err != nil {
		t.Fatal(err)
	}

	if len(launcher.calls) != 1 || !slices.Equal(launcher.calls[0], []string{"authorize-provisioning"}) {
		t.Fatalf("helperctl arguments: %q", launcher.calls)
	}

	for _, arg := range launcher.calls[0] {
		if strings.Contains(arg, "signature") || strings.Contains(arg, transportTestNonce) {
			t.Fatal("the capability reached argv")
		}
	}

	other := provisioningCapability()
	other.Claims.Intent = control.LabIntent{Operation: "CreateLab", ProfileID: testProfile}
	if err := checker.CheckProvisioningCapability(ctx, other); ErrorCode(err) != CodeInvalidRequest || len(launcher.calls) != 1 {
		t.Fatalf("another intent: %v", err)
	}
}

func TestCheckProvisioningCapabilityRefusals(t *testing.T) {
	for mode, code := range map[string]string{
		"denied":                    CodeAuthorizationDenied,
		"authorize-old-helperctl":   CodeInvalidRequest,
		"authorize-network-ready":   "",
		"authorize-wrong-operation": "",
		"authorize-lab":             "",
		"authorize-lease":           "",
		"authorize-prepared-lease":  "",
		"authorize-helper-info":     "",
	} {
		launcher := &fakeLauncher{mode: mode}
		checker := newCommandProvider(launcher).Transport().(ProvisioningCheckTransport)

		err := checker.CheckProvisioningCapability(context.Background(), provisioningCapability())
		if err == nil || (code != "" && ErrorCode(err) != code) || len(launcher.calls) != 1 {
			t.Errorf("%s: %v after %d calls", mode, err, len(launcher.calls))
		}

		if err != nil && (strings.Contains(err.Error(), "signature") || strings.Contains(err.Error(), transportTestNonce)) {
			t.Errorf("%s: the error carries the capability: %v", mode, err)
		}
	}
}
