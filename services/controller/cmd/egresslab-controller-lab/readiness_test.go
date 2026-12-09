package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func (h *harness) runtimeState() []byte {
	h.t.Helper()

	data, err := os.ReadFile(filepath.Join(h.dir, control.RuntimeStateFile))
	if err != nil && !os.IsNotExist(err) {
		h.t.Fatal(err)
	}

	return data
}

func (f *fakeRuntime) CheckProvisioningCapability(_ context.Context, c control.LabCapability) error {
	f.record("AuthorizeCheck")

	f.mu.Lock()
	defer f.mu.Unlock()
	f.provisioningChecks = append(f.provisioningChecks, c)

	return f.provisioningErr
}

func TestRuntimeReadinessArgs(t *testing.T) {
	h := newHarness(t)
	level := strconv.Itoa(control.LabRouteTrafficInterface)

	for _, args := range [][]string{
		{"verify-runtime-readiness"},
		{"verify-runtime-readiness", runtimeA},
		{"verify-runtime-readiness", "runtime_0123", level},
		{"verify-runtime-readiness", runtimeA, strconv.Itoa(control.LabRouteMonitorInterface)},
		{"verify-runtime-readiness", runtimeA, "0" + level},
		{"verify-runtime-readiness", runtimeA, "+" + level},
		{"verify-runtime-readiness", runtimeA, level, "extra"},
		{"verify-runtime-authorization", runtimeA},
		{"verify-runtime-authorization", "runtime_0123", level},
		{"verify-runtime-authorization", runtimeA, strconv.Itoa(control.LabRouteMonitorInterface)},
		{"-approve", "trust-ready-runtime", runtimeA, "six"},
	} {
		if err := h.run(append([]string{"-wsl-distro", "Ubuntu-A"}, args...)...); err == nil ||
			!strings.HasPrefix(err.Error(), "usage:") {
			t.Fatalf("%q: %v", args, err)
		}
	}

	if err := h.run("-wsl-distro", "Ubuntu-A", "trust-ready-runtime", runtimeA, level); err == nil ||
		!strings.Contains(err.Error(), "requires -approve") {
		t.Fatalf("trust without approval: %v", err)
	}

	if h.reached != 0 || h.runtimeState() != nil {
		t.Fatal("a refused command reached the runtime or the trusted runtimes")
	}
}

func TestVerifyRuntimeReadinessCommand(t *testing.T) {
	h := newHarness(t)
	a := h.runtimes["Ubuntu-A"]
	a.info.Interface = control.LabRouteTrafficInterface

	h.requireCode(labruntime.CodeInvalidRequest, "verify-runtime-readiness", runtimeA,
		strconv.Itoa(control.LabRouteTrafficInterface))

	for _, level := range labops.ReadinessInterfaces {
		h.mustRun("-wsl-distro", "Ubuntu-A", "verify-runtime-readiness", runtimeA, strconv.Itoa(level))

		var got map[string]any
		if err := json.Unmarshal(h.out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}

		if got["runtime_id"] != runtimeA || got["helper_id"] != epoch1 || got["ready_for_trust"] != true ||
			got["provider"] != "wsl" || got["target"] != "Ubuntu-A" {
			t.Fatalf("readiness: %s", h.out.String())
		}

		if _, ok := got["authenticated"]; ok {
			t.Fatalf("readiness claims authentication: %s", h.out.String())
		}
	}

	h.requireCode(labruntime.CodeRuntimeUntrusted, "-wsl-distro", "Ubuntu-A", "verify-runtime-readiness", runtimeB,
		strconv.Itoa(control.LabRouteTrafficInterface))

	if h.runtimeState() != nil {
		t.Fatal("readiness wrote the trusted runtimes")
	}
}

func TestTrustReadyRuntimeCommand(t *testing.T) {
	h := newHarness(t)
	a := h.runtimes["Ubuntu-A"]
	a.info.Interface = control.LabRouteMonitorInterface
	level := strconv.Itoa(control.LabRouteTrafficInterface)

	h.requireCode(labruntime.CodeOperationDisabled, "-approve", "-wsl-distro", "Ubuntu-A", "trust-ready-runtime",
		runtimeA, level)

	a.info.Interface = control.LabRouteTrafficInterface
	a.labs["profile_0123456789abcdef0123456789abcdef"] = labNS
	h.requireCode(labruntime.CodeLabExists, "-approve", "-wsl-distro", "Ubuntu-A", "trust-ready-runtime",
		runtimeA, level)

	if h.runtimeState() != nil {
		t.Fatal("a refused trust wrote the trusted runtimes")
	}

	delete(a.labs, "profile_0123456789abcdef0123456789abcdef")
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-ready-runtime", runtimeA, level)

	state, err := control.LoadRuntimeState(h.dir)
	if err != nil {
		t.Fatal(err)
	}

	rt, ok := state.RuntimeFor("wsl", "Ubuntu-A")
	if !ok || rt.ID != runtimeA || rt.PublicKeySHA256 != a.info.PublicKeySHA256 || len(state.Runtimes) != 1 {
		t.Fatalf("trusted runtimes: %+v", state.Runtimes)
	}

	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "create-lab", h.profile.ID)
}

func TestVerifyRuntimeAuthorizationCommand(t *testing.T) {
	h := newHarness(t)
	a := h.runtimes["Ubuntu-A"]
	a.info.Interface = control.LabRouteTrafficInterface
	level := strconv.Itoa(control.LabRouteTrafficInterface)

	h.mustRun("-wsl-distro", "Ubuntu-A", "verify-runtime-authorization", runtimeA, level)

	var got map[string]any
	if err := json.Unmarshal(h.out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	if got["runtime_id"] != runtimeA || got["helper_id"] != epoch1 || got["capability_verified"] != true ||
		got["ready_for_trust"] != true || got["provider"] != "wsl" || got["target"] != "Ubuntu-A" {
		t.Fatalf("authorization: %s", h.out.String())
	}

	if _, ok := got["authenticated"]; ok {
		t.Fatalf("authorization claims authentication: %s", h.out.String())
	}

	if len(a.provisioningChecks) != 1 {
		t.Fatalf("%d provisioning checks", len(a.provisioningChecks))
	}

	check := a.provisioningChecks[0]
	if check.Claims.Intent != (control.LabIntent{Operation: control.LabProvisioningCheckOp}) ||
		strings.Contains(h.out.String(), check.Signature) || strings.Contains(h.out.String(), check.Claims.Nonce) {
		t.Fatalf("check %+v, output %s", check.Claims, h.out.String())
	}

	if h.runtimeState() != nil {
		t.Fatal("an authorization check wrote the trusted runtimes")
	}

	a.provisioningErr = labruntime.Errorf(labruntime.CodeAuthorizationDenied, "authorization denied")
	h.requireCode(labruntime.CodeAuthorizationDenied, "-wsl-distro", "Ubuntu-A", "verify-runtime-authorization",
		runtimeA, level)
	h.requireCode(labruntime.CodeAuthorizationDenied, "-approve", "-wsl-distro", "Ubuntu-A", "trust-ready-runtime",
		runtimeA, level)

	if h.runtimeState() != nil || len(a.provisioningChecks) != 3 {
		t.Fatal("a refused check trusted the runtime or was retried")
	}
}
