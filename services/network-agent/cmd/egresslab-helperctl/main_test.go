package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperipc"
)

const validCapability = `{"claims":{"version":1,"intent":{"operation":"CreateLab","profile_id":"profile_0123456789abcdef","namespace":""},` +
	`"helper_id":"helper_0123456789abcdef0123456789abcdef","nonce":"00112233445566778899aabbccddeeff",` +
	`"issued_at":1795500000,"not_after":1795500030},"signature":"x"}`

func TestReadCapability(t *testing.T) {
	capability, err := readCapability(strings.NewReader(validCapability + "\n"))
	if err != nil || capability.Claims.Intent.ProfileID != "profile_0123456789abcdef" {
		t.Fatalf("valid capability: %+v %v", capability, err)
	}

	for name, input := range map[string]string{
		"empty":         "",
		"oversized":     strings.Repeat(" ", maxCapabilityBytes) + validCapability,
		"unknown field": strings.Replace(validCapability, `"signature"`, `"admin":true,"signature"`, 1),
		"nested field":  strings.Replace(validCapability, `"nonce"`, `"scope":"all","nonce"`, 1),
		"trailing data": validCapability + validCapability,
		"not JSON":      "capability",
		"repeated key":  strings.Replace(validCapability, `"nonce"`, `"nonce":"n","nonce"`, 1),
		"key two cases": strings.Replace(validCapability, `"nonce"`, `"Nonce":"n","nonce"`, 1),
	} {
		if _, err := readCapability(strings.NewReader(input)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestCommandTimeout(t *testing.T) {
	for _, command := range []string{"probe-egress", "probe-egress-multi", "probe-egress-route"} {
		if got := commandTimeout(command); got != probeCallTimeout {
			t.Errorf("%s: %v, want the probe limit %v", command, got, probeCallTimeout)
		}
	}

	for _, command := range []string{"ping", "create-lab", "connect-route", "disconnect", "route-probe-target"} {
		if got := commandTimeout(command); got != callTimeout {
			t.Errorf("%s: %v, want %v", command, got, callTimeout)
		}
	}
}

func TestRunRejectsBadArguments(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"ping", "extra"},
		{"helper-interface", "extra"},
		{"create-lab"},
		{"create-lab", "profile_0123"},
		{"verify-lab", "profile_0123456789abcdef"},
		{"delete-lab", "profile_0123456789abcdef", "../default"},
		{"connect-tunnel", "profile_0123456789abcdef"},
		{"connect-tunnel", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef"},
		{"connect-tunnel", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef", "wgstage_x"},
		{"connect-tunnel", "profile_0123456789abcdef", "../default", "wgstage_0123456789abcdef0123456789abcdef"},
		{"connect-tunnel", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef",
			"wgstage_0123456789abcdef0123456789abcdef", "extra"},
		{"disconnect", "profile_0123456789abcdef"},
		{"disconnect", "profile_0123456789abcdef", "egresslab-lab-x"},
		{"disconnect", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef", "extra"},
		{"stage-info"},
		{"stage-info", "profile_x"},
		{"stage-info", "profile_0123456789abcdef", "extra"},
		{"lease-info"},
		{"lease-info", "profile_0123456789abcdef"},
		{"lease-info", "profile_x", "egresslab-lab-0123456789abcdef"},
		{"lease-info", "profile_0123456789abcdef", "../default"},
		{"lease-info", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef", "extra"},
		{"probe-egress", "profile_0123456789abcdef"},
		{"probe-egress", "profile_0123456789abcdef", "egresslab-lab-x"},
		{"probe-egress", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef", "1.1.1.1"},
		{"probe-egress", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef", "https://example.com"},
	} {
		var out bytes.Buffer
		if err := run(args, strings.NewReader(validCapability), &out); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%q: %v", args, err)
		}

		if out.Len() != 0 {
			t.Errorf("%q printed output", args)
		}
	}

	// The capability is checked before any socket is touched.
	if err := run([]string{"create-lab", "profile_0123456789abcdef"}, strings.NewReader("{}{}"), &bytes.Buffer{}); err == nil ||
		err.Error() != "trailing capability data" {
		t.Fatalf("bad capability: %v", err)
	}

	connect := []string{"connect-tunnel", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef",
		"wgstage_0123456789abcdef0123456789abcdef"}
	if err := run(connect, strings.NewReader("{}{}"), &bytes.Buffer{}); err == nil || err.Error() != "trailing capability data" {
		t.Fatalf("bad tunnel capability: %v", err)
	}

	probe := []string{"probe-egress", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef"}
	err := run(probe, strings.NewReader("{}{}"), &bytes.Buffer{})
	if err == nil || err.Error() != "trailing capability data" {
		t.Fatalf("bad probe capability: %v", err)
	}
}

func TestFailureOutputCarriesCode(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code string
	}{
		{&helperipc.Error{Code: helperipc.CodeLabBusy, Message: "busy"}, helperipc.CodeLabBusy},
		{usageError(), helperipc.CodeInvalidRequest},
		{errors.New("helper returned an invalid response"), helperipc.CodeInternal},
	} {
		var out bytes.Buffer
		writeFailure(&out, tt.err)

		var resp helperipc.Response
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil || resp.OK || resp.Code != tt.code ||
			resp.Error != tt.err.Error() || resp.Version != helperipc.Version {
			t.Errorf("%v: %s", tt.err, out.String())
		}
	}

	if _, err := readCapability(strings.NewReader("")); helperipc.ErrorCode(err) != helperipc.CodeInvalidRequest {
		t.Errorf("capability error code: %v", err)
	}
}

func TestMultiProbeCommandArguments(t *testing.T) {
	profile := "profile_0123456789abcdef"
	namespace := "egresslab-lab-0123456789abcdef"

	for _, args := range [][]string{
		{"multi-probe-policy", "extra"},
		{"probe-egress-multi"},
		{"probe-egress-multi", profile},
		{"probe-egress-multi", "invalid-profile", namespace},
		{"probe-egress-multi", profile, "../default"},
		{"probe-egress-multi", profile, namespace, "9.9.9.9"},
		{"probe-egress-multi", profile, namespace, "https://example.com/"},
		{"probe-egress-multi", profile, namespace, "--insecure"},
		{"multi-probe-target"},
		{"multi-probe-target", profile},
		{"multi-probe-target", profile, "../default"},
		{"multi-probe-target", profile, namespace, "extra"},
		{"multi-probe-target", "invalid-profile", namespace},
	} {
		var out bytes.Buffer

		err := run(args, strings.NewReader(validCapability), &out)
		if err == nil || !strings.Contains(err.Error(), "usage") || out.Len() != 0 {
			t.Fatalf("invalid arguments accepted: %v %v", args, err)
		}
	}
}

// Refused before the helper is contacted, including a capability for another operation.
func TestMultiProbeRequiresCapability(t *testing.T) {
	args := []string{"probe-egress-multi", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef"}

	for _, input := range []string{"", "not JSON", "{}{}", validCapability} {
		var out bytes.Buffer

		err := run(args, strings.NewReader(input), &out)
		if helperipc.ErrorCode(err) != helperipc.CodeInvalidRequest || out.Len() != 0 {
			t.Fatalf("invalid capability %q accepted: %v", input, err)
		}
	}
}

func TestCandidateCommandArguments(t *testing.T) {
	profile := "profile_0123456789abcdef"
	namespace := "egresslab-lab-0123456789abcdef"

	for _, args := range [][]string{
		{"reserve-egress-candidate"},
		{"reserve-egress-candidate", profile},
		{"reserve-egress-candidate", profile, "../default"},
		{"reserve-egress-candidate", "invalid", namespace},
		{"reserve-egress-candidate", profile, namespace, "8.8.4.4"},
		{"reserve-egress-candidate", profile, namespace, "--force"},
	} {
		var out bytes.Buffer

		err := run(args, strings.NewReader(validCapability), &out)
		if err == nil || !strings.Contains(err.Error(), "usage") || out.Len() != 0 {
			t.Fatalf("invalid candidate arguments accepted: %v %v", args, err)
		}
	}
}

// Refused before the helper is contacted, including a capability for another operation.
func TestCandidateCommandRequiresCapability(t *testing.T) {
	args := []string{"reserve-egress-candidate", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef"}
	v2 := `{"claims":{"version":1,"intent":{"operation":"PermitMultiProbeV2","profile_id":"profile_0123456789abcdef",` +
		`"namespace":"egresslab-lab-0123456789abcdef","probe_ipv4":"9.9.9.9",` +
		`"tunnel_generation":"tunnelgen_0123456789abcdef0123456789abcdef"},` +
		`"helper_id":"helper_0123456789abcdef0123456789abcdef","nonce":"00112233445566778899aabbccddeeff",` +
		`"issued_at":1795500000,"not_after":1795500030},"signature":"x"}`
	foreignProfile := `{"claims":{"version":1,"intent":{"operation":"ReserveEgressCandidateV1",` +
		`"profile_id":"profile_ffffffffffffffff","namespace":"egresslab-lab-0123456789abcdef","probe_ipv4":"9.9.9.9",` +
		`"tunnel_generation":"tunnelgen_0123456789abcdef0123456789abcdef",` +
		`"evidence_nonce":"ffeeddccbbaa99887766554433221100"},` +
		`"helper_id":"helper_0123456789abcdef0123456789abcdef","nonce":"00112233445566778899aabbccddeeff",` +
		`"issued_at":1795500000,"not_after":1795500030},"signature":"x"}`

	for _, input := range []string{
		"",
		"not JSON",
		"{}{}",
		validCapability,
		`{"claims":{"intent":{"operation":"PermitMultiProbeV2"}}}`,
		v2,
		foreignProfile,
	} {
		var out bytes.Buffer

		err := run(args, strings.NewReader(input), &out)
		if helperipc.ErrorCode(err) != helperipc.CodeInvalidRequest || out.Len() != 0 {
			t.Fatalf("invalid candidate capability %q accepted: %v", input, err)
		}
	}
}

// A capability that matches the arguments passes every local check and reaches the socket, which
// here does not exist: the command is wired, and nothing local refused it.
func TestCandidateCommandReachesHelper(t *testing.T) {
	previous := socketPath
	socketPath = filepath.Join(t.TempDir(), "missing.sock")
	t.Cleanup(func() { socketPath = previous })

	capability := `{"claims":{"version":1,"intent":{"operation":"ReserveEgressCandidateV1",` +
		`"profile_id":"profile_0123456789abcdef","namespace":"egresslab-lab-0123456789abcdef","probe_ipv4":"9.9.9.9",` +
		`"tunnel_generation":"tunnelgen_0123456789abcdef0123456789abcdef",` +
		`"evidence_nonce":"ffeeddccbbaa99887766554433221100"},` +
		`"helper_id":"helper_0123456789abcdef0123456789abcdef","nonce":"00112233445566778899aabbccddeeff",` +
		`"issued_at":1795500000,"not_after":1795500030},"signature":"x"}`

	var out bytes.Buffer

	err := run([]string{"reserve-egress-candidate", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef"},
		strings.NewReader(capability), &out)
	if helperipc.ErrorCode(err) != helperipc.CodeRuntimeUnavailable || out.Len() != 0 {
		t.Fatalf("candidate command did not reach the helper socket: %v", err)
	}
}

func TestAuthorizeProvisioningCommand(t *testing.T) {
	previous := socketPath
	socketPath = filepath.Join(t.TempDir(), "missing.sock")
	t.Cleanup(func() { socketPath = previous })

	capability := `{"claims":{"version":1,"intent":{"operation":"ProvisioningCheckV1","profile_id":"","namespace":""},` +
		`"helper_id":"helper_0123456789abcdef0123456789abcdef","nonce":"00112233445566778899aabbccddeeff",` +
		`"issued_at":1795500000,"not_after":1795500030},"signature":"c2VjcmV0LXNpZ25hdHVyZQ"}`

	var out bytes.Buffer
	if err := run([]string{"authorize-provisioning", "extra"}, strings.NewReader(capability), &out); err == nil ||
		!strings.Contains(err.Error(), "usage") || out.Len() != 0 {
		t.Fatalf("extra argument: %v", err)
	}

	if err := run([]string{"authorize-provisioning"}, strings.NewReader(capability+capability), &out); err == nil ||
		err.Error() != "trailing capability data" || out.Len() != 0 {
		t.Fatalf("bad capability: %v", err)
	}

	err := run([]string{"authorize-provisioning"}, strings.NewReader(capability), &out)
	if helperipc.ErrorCode(err) != helperipc.CodeRuntimeUnavailable || out.Len() != 0 {
		t.Fatalf("authorize-provisioning did not reach the helper socket: %v", err)
	}

	var failure bytes.Buffer
	writeFailure(&failure, err)
	for _, secret := range []string{"c2VjcmV0LXNpZ25hdHVyZQ", "00112233445566778899aabbccddeeff"} {
		if strings.Contains(err.Error(), secret) || strings.Contains(failure.String(), secret) {
			t.Fatalf("failure output carries the capability: %s", failure.String())
		}
	}
}

// The intent is helperctl's own, never the capability's: a capability for anything else fails at the
// helper.
func TestAuthorizeProvisioningSendsItsOwnIntent(t *testing.T) {
	dir, err := os.MkdirTemp("", "hctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	listener, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	requests := make(chan helperipc.Request, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		var req helperipc.Request
		if helperipc.ReadFrame(conn, &req) != nil {
			return
		}
		requests <- req
		_ = helperipc.WriteFrame(conn, helperipc.Response{Version: helperipc.Version, Operation: req.Operation, OK: true})
	}()

	previous := socketPath
	socketPath = filepath.Join(dir, "s")
	t.Cleanup(func() { socketPath = previous })

	var out bytes.Buffer
	if err := run([]string{"authorize-provisioning"}, strings.NewReader(validCapability), &out); err != nil {
		t.Fatal(err)
	}

	req := <-requests
	if req.Operation != helperipc.OpAuthorizeCheck || req.Intent == nil ||
		*req.Intent != (helperauth.Intent{Operation: helperauth.OpProvisioningCheck}) ||
		req.Capability == nil || req.Capability.Claims.Intent.Operation != helperauth.OpCreateLab || len(req.Config) != 0 {
		t.Fatalf("request: %+v", req)
	}

	var resp helperipc.Response
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil || !resp.OK || resp.Operation != helperipc.OpAuthorizeCheck {
		t.Fatalf("output: %s", out.String())
	}
}

func TestLeaseInfoCommandReachesHelper(t *testing.T) {
	previous := socketPath
	socketPath = filepath.Join(t.TempDir(), "missing.sock")
	t.Cleanup(func() { socketPath = previous })

	var out bytes.Buffer

	err := run([]string{"lease-info", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef"}, strings.NewReader(""), &out)
	if helperipc.ErrorCode(err) != helperipc.CodeRuntimeUnavailable || out.Len() != 0 {
		t.Fatalf("lease-info did not reach the helper socket: %v", err)
	}
}

func TestMultiProbeV1CapabilityRefused(t *testing.T) {
	v1 := `{"claims":{"version":1,"intent":{"operation":"PermitMultiProbeV1","profile_id":"profile_0123456789abcdef",` +
		`"namespace":"egresslab-lab-0123456789abcdef","probe_ipv4":"9.9.9.9"},` +
		`"helper_id":"helper_0123456789abcdef0123456789abcdef","nonce":"00112233445566778899aabbccddeeff",` +
		`"issued_at":1795500000,"not_after":1795500030},"signature":"x"}`
	v1WithGeneration := strings.Replace(v1, `"probe_ipv4":"9.9.9.9"`,
		`"probe_ipv4":"9.9.9.9","tunnel_generation":"tunnelgen_0123456789abcdef0123456789abcdef"`, 1)
	args := []string{"probe-egress-multi", "profile_0123456789abcdef", "egresslab-lab-0123456789abcdef"}

	for _, input := range []string{v1, v1WithGeneration} {
		var out bytes.Buffer

		if err := run(args, strings.NewReader(input), &out); helperipc.ErrorCode(err) != helperipc.CodeInvalidRequest ||
			!strings.Contains(err.Error(), "generation-bound") || out.Len() != 0 {
			t.Fatalf("V1 capability reached IPC: %v", err)
		}
	}
}

func TestPrepareLeaseCommand(t *testing.T) {
	profile := "profile_0123456789abcdef"
	namespace := "egresslab-lab-0123456789abcdef"
	args := []string{"prepare-egress-lease", profile, namespace}

	for _, bad := range [][]string{
		{"prepare-egress-lease"},
		{"prepare-egress-lease", profile},
		{"prepare-egress-lease", profile, "../default"},
		{"prepare-egress-lease", profile, namespace, "8.8.4.4"},
		{"prepare-egress-lease", profile, namespace, "reservation_0123456789abcdef0123456789abcdef"},
	} {
		var out bytes.Buffer

		if err := run(bad, strings.NewReader(validCapability), &out); err == nil || !strings.Contains(err.Error(), "usage") ||
			out.Len() != 0 {
			t.Fatalf("invalid preparation arguments accepted: %v %v", bad, err)
		}
	}

	intent, err := helperauth.NewPrepareEgressLeaseIntent(profile, namespace, "9.9.9.9",
		"tunnelgen_0123456789abcdef0123456789abcdef", "ffeeddccbbaa99887766554433221100",
		"aabbccddeeff00112233445566778899", "runtime_0123456789abcdef0123456789abcdef",
		"authority_0123456789abcdef0123456789abcdef", "reservation_0123456789abcdef0123456789abcdef", "8.8.4.4")
	if err != nil {
		t.Fatal(err)
	}

	encode := func(intent helperauth.Intent) string {
		payload, err := json.Marshal(helperauth.SignedCapability{
			Claims:    helperauth.Claims{Version: 1, Intent: intent},
			Signature: "test-only",
		})
		if err != nil {
			t.Fatal(err)
		}

		return string(payload)
	}

	foreign := intent
	foreign.Namespace = "egresslab-lab-ffffffffffffffff"

	// Refused before any socket is touched, including a preparation for another lab.
	for _, input := range []string{"", "{}{}", validCapability,
		`{"claims":{"intent":{"operation":"ReserveEgressCandidateV1"}}}`, encode(foreign)} {
		var out bytes.Buffer

		if err := run(args, strings.NewReader(input), &out); helperipc.ErrorCode(err) != helperipc.CodeInvalidRequest ||
			out.Len() != 0 {
			t.Fatalf("invalid preparation input accepted: %v", err)
		}
	}

	// The wiring, against a socket that does not exist; no helper is contacted.
	previous := socketPath
	socketPath = filepath.Join(t.TempDir(), "missing.sock")
	t.Cleanup(func() { socketPath = previous })

	var out bytes.Buffer
	if err := run(args, strings.NewReader(encode(intent)), &out); helperipc.ErrorCode(err) != helperipc.CodeRuntimeUnavailable {
		t.Fatalf("command did not reach the test socket: %v", err)
	}
}

func TestRevokeLeaseCommand(t *testing.T) {
	profile := "profile_0123456789abcdef"
	namespace := "egresslab-lab-0123456789abcdef"
	args := []string{"revoke-egress-lease", profile, namespace}

	for _, bad := range [][]string{
		{"revoke-egress-lease"},
		{"revoke-egress-lease", profile},
		{"revoke-egress-lease", profile, "../default"},
		{"revoke-egress-lease", "invalid-profile", namespace},
		{"revoke-egress-lease", profile, namespace, "reservation_0123456789abcdef0123456789abcdef"},
	} {
		var out bytes.Buffer

		if err := run(bad, strings.NewReader(validCapability), &out); err == nil || !strings.Contains(err.Error(), "usage") ||
			out.Len() != 0 {
			t.Fatalf("invalid revocation arguments accepted: %v %v", bad, err)
		}
	}

	preparation, err := helperauth.NewPrepareEgressLeaseIntent(profile, namespace, "9.9.9.9",
		"tunnelgen_0123456789abcdef0123456789abcdef", "ffeeddccbbaa99887766554433221100",
		"aabbccddeeff00112233445566778899", "runtime_0123456789abcdef0123456789abcdef",
		"authority_0123456789abcdef0123456789abcdef", "reservation_0123456789abcdef0123456789abcdef", "8.8.4.4")
	if err != nil {
		t.Fatal(err)
	}

	revocation, err := helperauth.NewRevokeEgressLeaseIntent(preparation)
	if err != nil {
		t.Fatal(err)
	}

	encode := func(intent helperauth.Intent) string {
		payload, err := json.Marshal(helperauth.SignedCapability{
			Claims:    helperauth.Claims{Version: 1, Intent: intent},
			Signature: "test-only",
		})
		if err != nil {
			t.Fatal(err)
		}

		return string(payload)
	}

	foreign := revocation
	foreign.Namespace = "egresslab-lab-ffffffffffffffff"

	// Refused before any socket is touched, a preparation capability included.
	for _, input := range []string{"", "{}{}", validCapability, encode(preparation), encode(foreign)} {
		var out bytes.Buffer

		if err := run(args, strings.NewReader(input), &out); helperipc.ErrorCode(err) != helperipc.CodeInvalidRequest ||
			out.Len() != 0 {
			t.Fatalf("invalid revocation input accepted: %v", err)
		}
	}

	previous := socketPath
	socketPath = filepath.Join(t.TempDir(), "missing.sock")
	t.Cleanup(func() { socketPath = previous })

	var out bytes.Buffer
	if err := run(args, strings.NewReader(encode(revocation)), &out); helperipc.ErrorCode(err) != helperipc.CodeRuntimeUnavailable {
		t.Fatalf("command did not reach the test socket: %v", err)
	}
}

func TestHelperInfoKeepsItsOldShape(t *testing.T) {
	result := helperipc.Response{Version: helperipc.Version, Operation: helperipc.OpHelperInfo, OK: true,
		Info: &helperipc.HelperInfo{AuthorizationConfigured: true, HelperID: "helper_0123456789abcdef0123456789abcdef",
			Interface: helperipc.HelperInterface}}

	legacy, err := json.Marshal(shaped("helper-info", result))
	if err != nil || bytes.Contains(legacy, []byte(`"interface"`)) {
		t.Fatalf("helper-info printed the interface level: %s %v", legacy, err)
	}

	full, err := json.Marshal(shaped("helper-interface", result))
	if err != nil || !bytes.Contains(full, []byte(fmt.Sprintf(`"interface":%d`, helperipc.HelperInterface))) {
		t.Fatalf("helper-interface: %s %v", full, err)
	}

	if result.Info.Interface != helperipc.HelperInterface {
		t.Fatal("shaping changed the helper's reply")
	}
}

func TestHelperInterfaceCommandReachesHelper(t *testing.T) {
	previous := socketPath
	socketPath = filepath.Join(t.TempDir(), "missing.sock")
	t.Cleanup(func() { socketPath = previous })

	var out bytes.Buffer

	err := run([]string{"helper-interface"}, strings.NewReader(""), &out)
	if helperipc.ErrorCode(err) != helperipc.CodeRuntimeUnavailable || out.Len() != 0 {
		t.Fatalf("helper-interface did not reach the helper socket: %v", err)
	}
}

func TestReadStageInput(t *testing.T) {
	secret := "[Interface]\nPrivateKey = c2VjcmV0LWtleS1tYXRlcmlhbC1uZXZlci1lY2hvZWQ=\n"
	config := base64.StdEncoding.EncodeToString([]byte(secret))
	stage := func(config string) string {
		return `{"capability":` + validCapability + `,"config":"` + config + `"}`
	}

	input, err := readStageInput(strings.NewReader(stage(config) + "\n"))
	if err != nil || string(input.Config) != secret || input.Capability.Claims.Intent.ProfileID != "profile_0123456789abcdef" {
		t.Fatalf("valid stage input: %v", err)
	}

	large := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{'a'}, helperipc.MaxStagedConfigBytes+1))

	for name, raw := range map[string]string{
		"empty":         "",
		"no config":     `{"capability":` + validCapability + `}`,
		"empty config":  stage(""),
		"large config":  stage(large),
		"not base64":    stage("%%%" + secret[:9]),
		"unknown field": `{"capability":` + validCapability + `,"config":"` + config + `","path":"/tmp/x"}`,
		"trailing":      stage(config) + `{}`,
		"oversized":     stage(config) + strings.Repeat(" ", maxStageInputBytes),
		"repeated":      `{"capability":` + validCapability + `,"config":"` + config + `","config":"` + config + `"}`,
		"two cases":     `{"capability":` + validCapability + `,"Config":"` + config + `","config":"` + config + `"}`,
	} {
		_, err := readStageInput(strings.NewReader(raw))
		if helperipc.ErrorCode(err) != helperipc.CodeInvalidRequest {
			t.Fatalf("%s accepted: %v", name, err)
		}

		if strings.Contains(err.Error(), "PrivateKey") || strings.Contains(err.Error(), config[:12]) {
			t.Fatalf("%s echoed its input: %v", name, err)
		}
	}
}

func TestStageConfigCommandReachesHelper(t *testing.T) {
	previous := socketPath
	socketPath = filepath.Join(t.TempDir(), "missing.sock")
	t.Cleanup(func() { socketPath = previous })

	config := []byte("[Interface]\n")
	digest := helperipc.ConfigSHA256(config)

	var capability helperauth.SignedCapability
	if err := json.Unmarshal([]byte(validCapability), &capability); err != nil {
		t.Fatal(err)
	}

	capability.Claims.Intent = helperauth.Intent{
		Operation: helperauth.OpStageWireGuardConfig, ProfileID: "profile_0123456789abcdef", ConfigSHA256: digest,
	}

	input, err := json.Marshal(stageInput{Capability: capability, Config: config})
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer

	err = run([]string{"stage-config", "profile_0123456789abcdef"}, bytes.NewReader(input), &out)
	if helperipc.ErrorCode(err) != helperipc.CodeRuntimeUnavailable || out.Len() != 0 {
		t.Fatalf("stage-config did not reach the helper socket: %v", err)
	}

	for _, args := range [][]string{{"stage-config"}, {"stage-config", "profile_0123"}, {"stage-config", "profile_0123456789abcdef", "x"}} {
		if err := run(args, bytes.NewReader(input), &out); helperipc.ErrorCode(err) != helperipc.CodeInvalidRequest {
			t.Fatalf("%v accepted: %v", args, err)
		}
	}
}
