package labruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

const (
	testProfile   = "profile_0123456789abcdef"
	testNamespace = "egresslab-lab-0123456789abcdef"
	testHelperID  = "helper_0123456789abcdef0123456789abcdef"
	testStageID   = "wgstage_0123456789abcdef0123456789abcdef"

	transportTestGeneration = "tunnelgen_0123456789abcdef0123456789abcdef"
	transportTestNonce      = "00112233445566778899aabbccddeeff"
	transportEvidenceNonce  = "ffeeddccbbaa99887766554433221100"
)

var testFingerprint = strings.Repeat("ab", 32)

// TestFakeHelperctl is not a test: fakeLauncher runs the test binary as egresslab-helperctl.
func TestFakeHelperctl(t *testing.T) {
	mode := os.Getenv("EGRESSLAB_FAKE_HELPERCTL")
	if mode == "" {
		return
	}

	args := os.Args
	for i, arg := range args {
		if arg == "--" {
			args = args[i+1:]
			break
		}
	}

	// Like the real helperctl: a coded failure document on stdout, the message on stderr.
	failWith := func(code, msg string) {
		fmt.Printf("{\n  \"version\": 1,\n  \"operation\": \"\",\n  \"ok\": false,\n  \"network_ready\": false,\n  \"code\": %q,\n  \"error\": %q\n}\n", code, msg)
		fmt.Fprintln(os.Stderr, "helperctl:", msg)
		os.Exit(1)
	}
	fail := func(msg string) { failWith(CodeInvalidRequest, msg) }

	switch mode {
	case "denied":
		failWith(CodeAuthorizationDenied, "authorization denied")
	case "unknown-code":
		failWith("SOMETHING_NEW", "new failure")
	case "crash":
		fmt.Fprintln(os.Stderr, "wsl: the distribution is not installed")
		os.Exit(1)
	case "echo-crash":
		input, _ := io.ReadAll(os.Stdin)
		fmt.Fprintf(os.Stderr, "wsl: refused %s\n", input)
		os.Exit(1)
	case "noisy", "noisy-crash":
		// A launcher that is chatty on stderr: more than the 4 KiB kept.
		fmt.Fprintln(os.Stderr, "wsl: first line of the runtime's noise")
		fmt.Fprint(os.Stderr, strings.Repeat("x", 6000))

		if mode == "noisy-crash" {
			os.Exit(1)
		}
	}

	respond := func(op string, extra string) {
		fmt.Printf("{\n  \"version\": 1,\n  \"operation\": %q,\n  \"ok\": true,\n  \"network_ready\": false%s\n}\n", op, extra)
		os.Exit(0)
	}

	lab := func(state string) string {
		return fmt.Sprintf(",\n  \"lab\": {\"profile_id\": %q, \"namespace\": %q, \"state\": %q}", testProfile, testNamespace, state)
	}

	switch args[0] {
	case "ping":
		respond("Ping", "")
	case "authorize-provisioning":
		fakeAuthorizeProvisioning(mode, args, respond, fail, lab)
	case "helper-info":
		switch mode {
		case "no-legacy-info":
			failWith(CodeInternal, "helper-info was not expected")
		case "no-helper-info":
			fail("usage: egresslab-helperctl ping|helper-interface|recover-scan|list-labs|multi-probe-policy")
		case "interim-helper":
			respond("HelperInfo", fmt.Sprintf(",\n  \"helper_info\": {\"authorization_configured\": true, \"helper_id\": %q, \"public_key_sha256\": %q, \"interface\": 1}",
				testHelperID, testFingerprint))
		case "interim-restarted":
			respond("HelperInfo", fmt.Sprintf(",\n  \"helper_info\": {\"authorization_configured\": true, \"helper_id\": %q, \"public_key_sha256\": %q, \"interface\": 1}",
				testRestartedHelperID, testFingerprint))
		}
		respond("HelperInfo", fmt.Sprintf(",\n  \"helper_info\": {\"authorization_configured\": true, \"helper_id\": %q, \"public_key_sha256\": %q}",
			testHelperID, testFingerprint))
	case "helper-interface":
		switch mode {
		case "old-helper", "interim-helper", "interim-restarted":
			fail("usage: egresslab-helperctl ping|helper-info|recover-scan|list-labs|multi-probe-policy")
		case "interface-unavailable":
			failWith(CodeRuntimeUnavailable, "helper socket unavailable")
		}
		respond("HelperInfo", fmt.Sprintf(",\n  \"helper_info\": {\"authorization_configured\": true, \"helper_id\": %q, \"public_key_sha256\": %q, \"interface\": 1}",
			testHelperID, testFingerprint))
	case "list-labs":
		if mode == "no-lifecycle" {
			failWith(CodeOperationDisabled, "operation not enabled")
		}
		respond("ListLabs", fmt.Sprintf(",\n  \"labs\": [{\"profile_id\": %q, \"namespace\": %q, \"state\": \"sealed\"}]", testProfile, testNamespace))
	case "create-lab":
		var capability control.LabCapability
		data, _ := io.ReadAll(os.Stdin)
		if json.Unmarshal(data, &capability) != nil || capability.Claims.Intent.ProfileID != args[1] {
			fail("invalid capability JSON")
		}
		if mode == "garbage" {
			fmt.Print("not json")
			os.Exit(0)
		}
		if mode == "repeated-ok" {
			fmt.Printf("{\"version\": 1, \"operation\": \"CreateLab\", \"ok\": false, \"network_ready\": false, \"ok\": true%s}\n", lab("sealed"))
			os.Exit(0)
		}
		if mode == "repeated-failure" {
			respond("CreateLab", ",\n  \"OK\": false, \"code\": \"LAB_FAULTED\", \"error\": \"x\""+lab("sealed"))
		}
		respond("CreateLab", lab("sealed"))
	case "verify-lab":
		if mode == "tunnel" {
			respond("VerifyLab", lab(control.LabTunnelConfigured))
		}
		respond("VerifyLab", lab("sealed"))
	case "delete-lab":
		respond("DeleteLab", lab("deleted"))
	case "stage-info":
		switch mode {
		case "missing-stage":
			failWith(CodeStageNotFound, "WireGuard stage not found")
		case "foreign-stage":
			respond("StageInfo", fmt.Sprintf(",\n  \"stage\": {\"profile_id\": \"profile_ffffffffffffffff\", \"stage_id\": %q, \"vpn_lab_compatible\": true}", testStageID))
		case "no-stage-metadata":
			respond("StageInfo", "")
		}
		respond("StageInfo", fmt.Sprintf(",\n  \"stage\": {\"profile_id\": %q, \"stage_id\": %q, \"vpn_lab_compatible\": true}", testProfile, testStageID))
	case "stage-config":
		var input struct {
			Capability control.LabCapability `json:"capability"`
			Config     []byte                `json:"config"`
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil || json.Unmarshal(data, &input) != nil || len(args) != 2 ||
			input.Capability.Claims.Intent.ConfigSHA256 != control.WireGuardConfigSHA256(input.Config) {
			fail("invalid stage input JSON")
		}
		switch mode {
		case "old-helperctl":
			fail("usage: egresslab-helperctl ping|helper-info|helper-interface|recover-scan|list-labs|multi-probe-policy")
		case "config-refused":
			failWith(CodeConfigInvalid, "WireGuard config refused: not one the managed tunnel can use")
		case "old-helper":
			failWith(CodeOperationDisabled, "operation not enabled")
		case "foreign-stage":
			respond(control.LabStageConfigOp, fmt.Sprintf(",\n  \"stage\": {\"profile_id\": \"profile_ffffffffffffffff\", \"stage_id\": %q, \"vpn_lab_compatible\": true}", testStageID))
		case "stage-with-lab":
			respond(control.LabStageConfigOp, fmt.Sprintf(",\n  \"stage\": {\"profile_id\": %q, \"stage_id\": %q, \"vpn_lab_compatible\": true}%s", testProfile, testStageID, lab("sealed")))
		}
		respond(control.LabStageConfigOp, fmt.Sprintf(",\n  \"stage\": {\"profile_id\": %q, \"stage_id\": %q, \"vpn_lab_compatible\": true}", testProfile, testStageID))
	case "connect-tunnel":
		var capability control.LabCapability
		data, err := io.ReadAll(os.Stdin)
		if err != nil || json.Unmarshal(data, &capability) != nil || len(args) != 4 ||
			capability.Claims.Intent != (control.LabIntent{Operation: "ConnectTunnel", ProfileID: args[1], Namespace: args[2], StageID: args[3]}) {
			fail("invalid tunnel capability")
		}
		if mode == "stage-on-connect" {
			respond("ConnectTunnel", lab(control.LabTunnelConfigured)+fmt.Sprintf(",\n  \"stage\": {\"profile_id\": %q, \"stage_id\": %q, \"vpn_lab_compatible\": true}", testProfile, testStageID))
		}
		respond("ConnectTunnel", lab(control.LabTunnelConfigured))
	case "probe-egress":
		var capability control.LabCapability
		data, err := io.ReadAll(os.Stdin)
		if err != nil || len(args) != 3 || json.Unmarshal(data, &capability) != nil ||
			capability.Claims.Intent != (control.LabIntent{Operation: "PermitProbe", ProfileID: args[1], Namespace: args[2],
				ProbeIPv4: control.LabProbeIPv4}) {
			fail("invalid probe capability")
		}

		switch mode {
		case "probe-disabled":
			failWith(CodeOperationDisabled, "operation not enabled")
		case "probe-no-result":
			respond("PermitProbe", "")
		}

		profile, ip, extra := testProfile, "8.8.4.4", ""
		switch mode {
		case "probe-mismatch":
			profile = "profile_ffffffffffffffff"
		case "probe-private":
			ip = "10.0.0.1"
		case "probe-with-lab":
			extra = lab(control.LabTunnelConfigured)
		}

		respond("PermitProbe", extra+fmt.Sprintf(",\n  \"probe\": {\"profile_id\": %q, \"namespace\": %q, \"ipv4\": %q, "+
			"\"observed_at\": \"2026-11-25T06:00:00Z\", \"handshake_at\": \"2026-11-25T05:59:59Z\", "+
			"\"source\": \"cloudflare_trace\"}", profile, testNamespace, ip))

	case "multi-probe-policy":
		policy := control.LabMultiProbePolicy{
			Policy:          control.LabMultiProbeV2Op,
			IdentIPv4:       "9.9.9.9",
			HelperID:        testHelperID,
			RuntimeID:       "runtime_0123456789abcdef0123456789abcdef",
			PublicKeySHA256: testFingerprint,
		}

		switch mode {
		case "multi-disabled":
			failWith(CodeOperationDisabled, "operation not enabled")
		case "multi-invalid-policy":
			policy.IdentIPv4 = "10.0.0.1"
		case "multi-unsupported-policy":
			policy.Policy = "PermitMultiProbeV3"
		case "multi-failure-with-null-policy":
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x",`+
				`"multi_probe_policy":null}`, CodeOperationDisabled)
			os.Exit(1)
		case "multi-failure-with-policy":
			raw, _ := json.Marshal(policy)
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x",`+
				`"multi_probe_policy":%s}`, CodeOperationDisabled, raw)
			os.Exit(1)
		}

		raw, _ := json.Marshal(policy)
		respond(control.LabMultiProbePolicyOp, `,"multi_probe_policy":`+string(raw))
	case "multi-probe-target", "route-probe-target":
		data, err := io.ReadAll(os.Stdin)
		if err != nil || len(data) != 0 || len(args) != 3 || args[1] != testProfile || args[2] != testNamespace {
			fail("invalid target discovery")
		}

		target := control.LabMultiProbeTarget{
			ProfileID:        testProfile,
			Namespace:        testNamespace,
			TunnelGeneration: transportTestGeneration,
			LabMultiProbePolicy: control.LabMultiProbePolicy{
				Policy:          control.LabMultiProbeV2Op,
				IdentIPv4:       "9.9.9.9",
				HelperID:        testHelperID,
				RuntimeID:       "runtime_0123456789abcdef0123456789abcdef",
				PublicKeySHA256: testFingerprint,
			},
		}

		operation := control.LabMultiProbeTargetOp
		if args[0] == "route-probe-target" {
			operation = control.LabRouteProbeTargetOp
			target.Topology, target.Policy = control.TopologyDoubleHop, control.LabRouteProbeOp
			if mode == "route-legacy-target" {
				target.Policy = control.LabMultiProbeV2Op
			}
		}
		extra := ""

		switch mode {
		case "multi-disabled":
			failWith(CodeOperationDisabled, "operation not enabled")
		case "multi-target-v1":
			target.Policy = control.LabMultiProbeOp
		case "multi-target-missing-generation":
			target.TunnelGeneration = ""
		case "multi-target-foreign-profile":
			target.ProfileID = "profile_ffffffffffffffff"
		case "multi-target-foreign-namespace":
			target.Namespace = "egresslab-lab-ffffffffffffffff"
		case "multi-target-missing":
			respond(control.LabMultiProbeTargetOp, "")
		case "multi-target-with-lab":
			extra = lab(control.LabTunnelConfigured)
		case "multi-target-with-candidate":
			raw, _ := json.Marshal(testCandidateReceipt(time.Unix(1795500000, 0).UTC()))
			extra = `,"candidate":` + string(raw)
		case "multi-target-failure-with-null":
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x",`+
				`"multi_probe_target":null}`, CodeOperationDisabled)
			os.Exit(1)
		}

		raw, _ := json.Marshal(target)
		respond(operation, extra+`,"multi_probe_target":`+string(raw))
	case "probe-egress-route":
		var capability control.LabCapability
		data, err := io.ReadAll(os.Stdin)
		expected, intentErr := control.NewLabRouteProbeIntent(testProfile, testNamespace, "9.9.9.9", transportTestGeneration)
		if err != nil || intentErr != nil || len(args) != 3 || args[1] != testProfile || args[2] != testNamespace ||
			json.Unmarshal(data, &capability) != nil || capability.Claims.Intent != expected ||
			capability.Claims.Nonce != transportEvidenceNonce {
			fail("invalid combined probe request")
		}
		now := time.Now().UTC()
		hop := func(rawIP string) control.LabRouteHopObservation {
			ip := netip.MustParseAddr(rawIP)
			return control.LabRouteHopObservation{
				TunnelGeneration: transportTestGeneration, IPv4: ip, StartedAt: now, FinishedAt: now,
				ObservedAt: now, HandshakeAt: now.Add(-time.Second),
				Sources: []control.LabMultiProbeSourceInfo{
					{Source: control.LabProbeSource, DestinationIPv4: netip.MustParseAddr(control.LabProbeIPv4), IPv4: ip, ObservedAt: now},
					{Source: control.LabMultiProbeIdentSource, DestinationIPv4: netip.MustParseAddr("9.9.9.9"), IPv4: ip, ObservedAt: now},
				},
			}
		}
		info := control.LabRouteProbeInfo{
			ProfileID: testProfile, Namespace: testNamespace, Topology: control.TopologyDoubleHop,
			TunnelGeneration: transportTestGeneration, AttemptNonce: transportEvidenceNonce, ObservedAt: now,
			Entry: hop("8.8.8.8"), Exit: hop("8.8.4.4"),
		}
		if mode == "route-wrong-attempt" {
			info.AttemptNonce = transportTestNonce
		}
		raw, _ := json.Marshal(info)
		respond(control.LabRouteProbeOp, `,"route_probe":`+string(raw))
	case "probe-egress-multi":
		var capability control.LabCapability
		data, err := io.ReadAll(os.Stdin)
		if err != nil || len(args) != 3 || json.Unmarshal(data, &capability) != nil ||
			capability.Claims.Intent != (control.LabIntent{Operation: control.LabMultiProbeV2Op, ProfileID: args[1],
				Namespace: args[2], ProbeIPv4: "9.9.9.9", TunnelGeneration: transportTestGeneration}) ||
			capability.Claims.Nonce != transportTestNonce {
			fail("invalid generation-bound capability")
		}

		switch mode {
		case "multi-disabled":
			failWith(CodeOperationDisabled, "operation not enabled")
		case "multi-missing-result":
			respond(control.LabMultiProbeV2Op, "")
		}

		now := time.Unix(1795500000, 0).UTC()
		ip := netip.MustParseAddr("8.8.4.4")
		info := control.LabMultiProbeInfo{
			ProfileID:   testProfile,
			Namespace:   testNamespace,
			IPv4:        ip,
			StartedAt:   now,
			FinishedAt:  now,
			ObservedAt:  now,
			HandshakeAt: now.Add(-time.Second),
			Sources: []control.LabMultiProbeSourceInfo{
				{Source: control.LabProbeSource, DestinationIPv4: netip.MustParseAddr(control.LabProbeIPv4), IPv4: ip,
					ObservedAt: now},
				{Source: control.LabMultiProbeIdentSource, DestinationIPv4: netip.MustParseAddr("9.9.9.9"), IPv4: ip,
					ObservedAt: now},
			},
			TunnelGeneration: transportTestGeneration,
			AttemptNonce:     transportTestNonce,
		}

		op := control.LabMultiProbeV2Op

		switch mode {
		case "multi-wrong-generation":
			info.TunnelGeneration = "tunnelgen_ffffffffffffffffffffffffffffffff"
		case "multi-wrong-nonce":
			info.AttemptNonce = strings.Repeat("f", 32)
		case "multi-v1-evidence":
			info.TunnelGeneration, info.AttemptNonce = "", ""
		case "multi-v1-response":
			info.TunnelGeneration, info.AttemptNonce = "", ""
			op = control.LabMultiProbeOp
		case "multi-wrong-pin":
			info.Sources[1].DestinationIPv4 = netip.MustParseAddr("8.8.8.8")
		case "multi-mismatch":
			info.Sources[1].IPv4 = netip.MustParseAddr("8.8.8.8")
		case "multi-foreign-profile":
			info.ProfileID = "profile_ffffffffffffffff"
		case "multi-failure-with-null":
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x",`+
				`"multi_probe":null}`, CodeLabFaulted)
			os.Exit(1)
		case "multi-failure-with-evidence":
			raw, _ := json.Marshal(info)
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x",`+
				`"multi_probe":%s}`, CodeLabFaulted, raw)
			os.Exit(1)
		}

		raw, _ := json.Marshal(info)
		extra := ""
		if mode == "multi-with-lab" {
			extra = lab(control.LabTunnelConfigured)
		}

		respond(op, extra+`,"multi_probe":`+string(raw))
	case "reserve-egress-candidate", "reserve-route-egress-candidate":
		var capability control.LabCapability
		data, err := io.ReadAll(os.Stdin)
		constructor := control.NewLabReserveEgressCandidateIntent
		if args[0] == "reserve-route-egress-candidate" {
			constructor = control.NewLabReserveRouteEgressCandidateIntent
		}
		expected, intentErr := constructor(testProfile, testNamespace, "9.9.9.9",
			transportTestGeneration, transportEvidenceNonce)
		if err != nil || intentErr != nil || len(args) != 3 || args[1] != testProfile || args[2] != testNamespace ||
			json.Unmarshal(data, &capability) != nil || capability.Claims.Intent != expected ||
			capability.Claims.Nonce != transportTestNonce {
			fail("invalid candidate reservation request")
		}

		now := time.Unix(1795500000, 0).UTC()
		receipt := testCandidateReceipt(now)
		if expected.Operation == control.LabReserveRouteEgressCandidateOp {
			receipt.Topology, receipt.Policy = control.TopologyDoubleHop, control.LabRouteProbeOp
		}

		extra := ""

		switch mode {
		case "candidate-disabled":
			failWith(CodeOperationDisabled, "operation not enabled")
		case "candidate-evidence-unavailable":
			failWith(CodeEvidenceUnavailable, "evidence expired")
		case "candidate-missing":
			respond(control.LabReserveEgressCandidateOp, "")
		case "candidate-wrong-generation":
			receipt.TunnelGeneration = "tunnelgen_ffffffffffffffffffffffffffffffff"
		case "candidate-wrong-evidence":
			receipt.EvidenceNonce = strings.Repeat("a", 32)
		case "candidate-wrong-nonce":
			receipt.ReservationNonce = strings.Repeat("a", 32)
		case "candidate-foreign-helper":
			receipt.HelperID = "helper_ffffffffffffffffffffffffffffffff"
		case "candidate-private-ip":
			receipt.IPv4 = netip.MustParseAddr("10.0.0.1")
		case "candidate-extended-ttl":
			receipt.ExpiresAt = now.Add(61 * time.Second)
		case "candidate-with-lab":
			extra = lab(control.LabTunnelConfigured)
		case "candidate-failure-with-null":
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x","candidate":null}`,
				CodeEvidenceUnavailable)
			os.Exit(1)
		case "candidate-failure-with-candidate":
			raw, _ := json.Marshal(receipt)
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x","candidate":%s}`,
				CodeEvidenceUnavailable, raw)
			os.Exit(1)
		}

		raw, _ := json.Marshal(receipt)
		respond(expected.Operation, extra+`,"candidate":`+string(raw))
	case "prepare-egress-lease":
		var capability control.LabCapability
		data, err := io.ReadAll(os.Stdin)
		receipt := testPreparedLeaseReceipt()

		if err != nil || len(args) != 3 || args[1] != testProfile || args[2] != testNamespace ||
			json.Unmarshal(data, &capability) != nil || !receipt.MatchesCapability(capability) {
			fail("invalid lease preparation request")
		}

		extra := ""

		switch mode {
		case "prepare-disabled":
			failWith(CodeOperationDisabled, "operation not enabled")
		case "prepare-expired":
			failWith(CodeEvidenceUnavailable, "candidate expired")
		case "prepare-missing":
			respond(control.LabPrepareEgressLeaseOp, "")
		case "prepare-wrong-reservation":
			receipt.ReservationID = "reservation_ffffffffffffffffffffffffffffffff"
		case "prepare-wrong-nonce":
			receipt.PreparationNonce = strings.Repeat("f", 32)
		case "prepare-with-lab":
			extra = lab(control.LabTunnelConfigured)
		case "prepare-failure-with-null":
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x","prepared_lease":null}`,
				CodeEvidenceUnavailable)
			os.Exit(1)
		case "prepare-failure-with-lease":
			raw, _ := json.Marshal(receipt)
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x","prepared_lease":%s}`,
				CodeEvidenceUnavailable, raw)
			os.Exit(1)
		}

		raw, _ := json.Marshal(receipt)
		respond(control.LabPrepareEgressLeaseOp, extra+`,"prepared_lease":`+string(raw))
	case "revoke-egress-lease":
		var capability control.LabCapability
		data, err := io.ReadAll(os.Stdin)
		receipt := testRevokedLeaseReceipt(t)

		if err != nil || len(args) != 3 || args[1] != testProfile || args[2] != testNamespace ||
			json.Unmarshal(data, &capability) != nil || !receipt.MatchesCapability(capability) {
			fail("invalid revocation request")
		}

		extra := ""

		switch mode {
		case "revoke-disabled":
			failWith(CodeOperationDisabled, "operation not enabled")
		case "revoke-denied":
			failWith(CodeAuthorizationDenied, "authorization denied")
		case "revoke-uncertain":
			failWith(CodeStateUncertain, "revocation not confirmed; keep the helper running")
		case "revoke-missing":
			respond(control.LabRevokeEgressLeaseOp, "")
		case "revoke-not-retired":
			receipt.GenerationRetired = false
		case "revoke-wrong-nonce":
			receipt.RevocationNonce = strings.Repeat("f", 32)
		case "revoke-wrong-generation":
			receipt.Intent.TunnelGeneration = "tunnelgen_ffffffffffffffffffffffffffffffff"
		case "revoke-with-lab":
			extra = lab(control.LabSealed)
		case "revoke-failure-with-null":
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x","revoked_lease":null}`,
				CodeStateUncertain)
			os.Exit(1)
		case "revoke-failure-with-receipt":
			raw, _ := json.Marshal(receipt)
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x","revoked_lease":%s}`,
				CodeAuthorizationDenied, raw)
			os.Exit(1)
		}

		raw, _ := json.Marshal(receipt)
		respond(control.LabRevokeEgressLeaseOp, extra+`,"revoked_lease":`+string(raw))
	case "lease-info":
		data, err := io.ReadAll(os.Stdin)
		if err != nil || len(data) != 0 || len(args) != 3 || args[1] != testProfile || args[2] != testNamespace {
			fail("invalid lease request")
		}

		lease := testLease()
		extra := ""

		switch mode {
		case "lease-old-helperctl":
			failWith(CodeInvalidRequest, oldHelperctlUsage)
		case "lease-disabled":
			failWith(CodeOperationDisabled, "operation not enabled")
		case "lease-busy":
			failWith(CodeLabBusy, "another lab operation is in progress, or every managed tunnel slot is held")
		case "lease-unprepared":
			lease = control.LabLeaseInfo{ProfileID: testProfile, Namespace: testNamespace}
		case "lease-without-ids":
			lease.AuthorityID, lease.ReservationID = "", ""
		case "lease-foreign-profile":
			lease.ProfileID = "profile_ffffffffffffffff"
		case "lease-foreign-namespace":
			lease.Namespace = "egresslab-lab-ffffffffffffffff"
		case "lease-missing":
			respond("LeaseInfo", "")
		case "lease-with-lab":
			extra = lab(control.LabTunnelConfigured)
		case "lease-failure-with-null":
			fmt.Printf(`{"version":1,"operation":"","ok":false,"network_ready":false,"code":%q,"error":"x","lease":null}`,
				CodeLabBusy)
			os.Exit(1)
		}

		raw, _ := json.Marshal(lease)
		respond("LeaseInfo", extra+`,"lease":`+string(raw))
	case "disconnect":
		if mode == "faulted" {
			respond("Disconnect", lab(control.LabFaulted))
		}
		respond("Disconnect", lab("sealed"))
	}

	fail("unexpected arguments")
}

// oldHelperctlUsage is what a helperctl from before LeaseInfo prints for lease-info: its usage.
const oldHelperctlUsage = "usage: egresslab-helperctl ping|helper-info|recover-scan|list-labs|multi-probe-policy\n" +
	"       egresslab-helperctl create-lab PROFILE_ID < capability.json\n" +
	"       egresslab-helperctl stage-info PROFILE_ID"

func testLease() control.LabLeaseInfo {
	return control.LabLeaseInfo{
		ProfileID:     testProfile,
		Namespace:     testNamespace,
		Prepared:      true,
		AuthorityID:   "authority_0123456789abcdef0123456789abcdef",
		ReservationID: "reservation_0123456789abcdef0123456789abcdef",
		Healthy:       true,
	}
}

func testCandidateReceipt(now time.Time) control.LabCandidateInfo {
	return control.LabCandidateInfo{
		LabMultiProbeTarget: control.LabMultiProbeTarget{
			ProfileID:        testProfile,
			Namespace:        testNamespace,
			TunnelGeneration: transportTestGeneration,
			LabMultiProbePolicy: control.LabMultiProbePolicy{
				Policy:          control.LabMultiProbeV2Op,
				IdentIPv4:       "9.9.9.9",
				HelperID:        testHelperID,
				RuntimeID:       "runtime_0123456789abcdef0123456789abcdef",
				PublicKeySHA256: testFingerprint,
			},
		},
		EvidenceNonce:    transportEvidenceNonce,
		ReservationNonce: transportTestNonce,
		IPv4:             netip.MustParseAddr("8.8.4.4"),
		ObservedAt:       now,
		ExpiresAt:        now.Add(60 * time.Second),
	}
}

func testPreparedLeaseReceipt() control.LabPreparedLeaseInfo {
	return control.LabPreparedLeaseInfo{
		LabCandidateInfo: testCandidateReceipt(time.Unix(1795500000, 0).UTC()),
		AuthorityID:      "authority_0123456789abcdef0123456789abcdef",
		ReservationID:    "reservation_0123456789abcdef0123456789abcdef",
		PreparationNonce: "aabbccddeeff00112233445566778899",
	}
}

func testRevokedLeaseReceipt(t *testing.T) control.LabRevokedLeaseInfo {
	t.Helper()

	p := testPreparedLeaseReceipt()

	binding, err := control.NewLabPrepareEgressLeaseIntent(p.ProfileID, p.Namespace, p.IdentIPv4, p.TunnelGeneration,
		p.EvidenceNonce, p.ReservationNonce, p.RuntimeID, p.AuthorityID, p.ReservationID, p.IPv4.String())
	if err != nil {
		t.Fatal(err)
	}

	intent, err := control.NewLabRevokeEgressLeaseIntent(binding)
	if err != nil {
		t.Fatal(err)
	}

	return control.LabRevokedLeaseInfo{
		Intent:            intent,
		HelperID:          p.HelperID,
		PublicKeySHA256:   p.PublicKeySHA256,
		RevocationNonce:   "0123456789abcdef0123456789abcdef",
		GenerationRetired: true,
	}
}

type fakeLauncher struct {
	mode  string
	calls [][]string
}

func (f *fakeLauncher) kind() string   { return "fake" }
func (f *fakeLauncher) target() string { return "" }
func (f *fakeLauncher) name() string   { return "fake" }
func (f *fakeLauncher) detect() error  { return nil }

func (f *fakeLauncher) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	f.calls = append(f.calls, args)

	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestFakeHelperctl$", "--"}, args...)...)
	cmd.Env = append(secretenv.Inherited(), "EGRESSLAB_FAKE_HELPERCTL="+f.mode)

	return cmd, nil
}

func capabilityFor(profile string) control.LabCapability {
	return control.LabCapability{
		Claims: control.LabClaims{Version: 1, Intent: control.LabIntent{Operation: "CreateLab", ProfileID: profile}},
	}
}

func TestCommandTransport(t *testing.T) {
	ctx := context.Background()
	p := newCommandProvider(&fakeLauncher{mode: "ok"})
	tr := p.Transport()

	info, err := tr.HelperInfo(ctx)
	if err != nil || info.HelperID != testHelperID || info.PublicKeySHA256 != testFingerprint || info.Interface != 1 {
		t.Fatalf("helper info: %+v %v", info, err)
	}

	labs, err := tr.ListLabs(ctx)
	if err != nil || len(labs) != 1 || labs[0].Namespace != testNamespace {
		t.Fatalf("list: %+v %v", labs, err)
	}

	created, err := tr.CreateLab(ctx, testProfile, capabilityFor(testProfile))
	if err != nil || created.State != control.LabSealed {
		t.Fatalf("create: %+v %v", created, err)
	}

	if lab, err := tr.VerifyLab(ctx, testProfile, testNamespace); err != nil || lab.State != control.LabSealed {
		t.Fatalf("verify: %+v %v", lab, err)
	}

	if lab, err := tr.DeleteLab(ctx, testProfile, testNamespace); err != nil || lab.State != control.LabDeleted {
		t.Fatalf("delete: %+v %v", lab, err)
	}

	if status, err := p.Status(ctx); err != nil || !status.Reachable {
		t.Fatalf("status: %+v %v", status, err)
	}

	if caps, err := p.Capabilities(ctx); err != nil || !caps.AuthorizationConfigured || !caps.LabLifecycle {
		t.Fatalf("capabilities: %+v %v", caps, err)
	}
}

func TestCommandTransportFailures(t *testing.T) {
	ctx := context.Background()

	denied := newCommandProvider(&fakeLauncher{mode: "denied"})
	if _, err := denied.Transport().CreateLab(ctx, testProfile, capabilityFor(testProfile)); ErrorCode(err) != CodeAuthorizationDenied ||
		err.Error() != "AUTHORIZATION_DENIED: authorization denied" {
		t.Fatalf("denied: %v", err)
	}

	crash := newCommandProvider(&fakeLauncher{mode: "crash"})
	if _, err := crash.Transport().HelperInfo(ctx); ErrorCode(err) != CodeRuntimeUnavailable ||
		!strings.HasSuffix(err.Error(), ": wsl: the distribution is not installed") {
		t.Fatalf("runtime failure: %v", err)
	}

	echo := newCommandProvider(&fakeLauncher{mode: "echo-crash"})
	if _, err := echo.Transport().CreateLab(ctx, testProfile, capabilityFor(testProfile)); ErrorCode(err) != CodeRuntimeUnavailable ||
		!strings.HasSuffix(err.Error(), "helperctl create-lab failed: exit status 1") {
		t.Fatalf("a failed call with input: %v", err)
	}

	unknown := newCommandProvider(&fakeLauncher{mode: "unknown-code"})
	if _, err := unknown.Transport().HelperInfo(ctx); ErrorCode(err) != CodeInternal {
		t.Fatalf("unknown code: %v", err)
	}

	if status, err := denied.Status(ctx); err != nil || status.Reachable {
		t.Fatalf("unreachable status: %+v %v", status, err)
	}

	garbage := newCommandProvider(&fakeLauncher{mode: "garbage"})
	if _, err := garbage.Transport().CreateLab(ctx, testProfile, capabilityFor(testProfile)); ErrorCode(err) != CodeInternal ||
		!strings.Contains(err.Error(), "invalid helper response") {
		t.Fatalf("garbage: %v", err)
	}

	caps, err := newCommandProvider(&fakeLauncher{mode: "no-lifecycle"}).Capabilities(ctx)
	if err != nil || !caps.AuthorizationConfigured || caps.LabLifecycle {
		t.Fatalf("lifecycle off: %+v %v", caps, err)
	}
}

func TestTransportValidatesBeforeLaunching(t *testing.T) {
	ctx := context.Background()
	fake := &fakeLauncher{mode: "ok"}
	tr := newCommandProvider(fake).Transport()

	if _, err := tr.CreateLab(ctx, "profile_x", capabilityFor("profile_x")); err == nil {
		t.Error("malformed profile accepted")
	}

	if _, err := tr.CreateLab(ctx, testProfile, capabilityFor("profile_ffffffffffffffff")); err == nil {
		t.Error("capability for another profile sent")
	}

	other := capabilityFor(testProfile)
	other.Claims.Intent.Operation = "DeleteLab"

	if _, err := tr.CreateLab(ctx, testProfile, other); ErrorCode(err) != CodeInvalidRequest {
		t.Errorf("a capability for another operation was sent: %v", err)
	}

	if _, err := tr.VerifyLab(ctx, testProfile, "../default"); err == nil {
		t.Error("malformed namespace accepted")
	}

	if _, err := tr.DeleteLab(ctx, "profile_0123456789abcdef; reboot", testNamespace); err == nil {
		t.Error("shell metacharacters accepted")
	}

	if len(fake.calls) != 0 {
		t.Fatalf("launcher called for invalid requests: %q", fake.calls)
	}
}

func TestDecodeResponse(t *testing.T) {
	info := `"helper_info": {"authorization_configured": true, "helper_id": "` + testHelperID + `", "public_key_sha256": "` + testFingerprint + `"}`
	lab := func(state string) string {
		return `"lab": {"profile_id": "` + testProfile + `", "namespace": "` + testNamespace + `", "state": "` + state + `"}`
	}
	labs := func(items ...string) string { return `"labs": [` + strings.Join(items, ",") + `]` }
	item := func(profile, namespace, state string) string {
		return `{"profile_id": "` + profile + `", "namespace": "` + namespace + `", "state": "` + state + `"}`
	}
	doc := func(op string, extra ...string) string {
		fields := append([]string{`"version": 1`, `"operation": "` + op + `"`, `"ok": true`, `"network_ready": false`}, extra...)
		return "{" + strings.Join(fields, ", ") + "}\n"
	}

	good := map[string][2]string{
		"helper info":         {"HelperInfo", doc("HelperInfo", info)},
		"helper unconfigured": {"HelperInfo", doc("HelperInfo", `"helper_info": {"authorization_configured": false}`)},
		"empty list":          {"ListLabs", doc("ListLabs")},
		"list":                {"ListLabs", doc("ListLabs", labs(item(testProfile, testNamespace, "faulted")))},
		"create":              {"CreateLab", doc("CreateLab", lab("sealed"))},
		"delete":              {"DeleteLab", doc("DeleteLab", lab("deleted"))},
	}

	for name, tt := range good {
		if _, err := decodeResponse([]byte(tt[1]), tt[0]); err != nil {
			t.Errorf("%s rejected: %v", name, err)
		}
	}

	bad := map[string][2]string{
		"other operation":      {"VerifyLab", doc("DeleteLab", lab("deleted"))},
		"network ready":        {"CreateLab", strings.Replace(doc("CreateLab", lab("sealed")), `"network_ready": false`, `"network_ready": true`, 1)},
		"not ok":               {"CreateLab", strings.Replace(doc("CreateLab"), `"ok": true`, `"ok": false`, 1)},
		"unknown field":        {"CreateLab", doc("CreateLab", lab("sealed"), `"admin": true`)},
		"trailing document":    {"CreateLab", doc("CreateLab", lab("sealed")) + doc("CreateLab", lab("sealed"))},
		"identity on create":   {"CreateLab", doc("CreateLab", lab("sealed"), info)},
		"missing identity":     {"HelperInfo", doc("HelperInfo")},
		"malformed identity":   {"HelperInfo", doc("HelperInfo", `"helper_info": {"authorization_configured": true, "helper_id": "helper_1"}`)},
		"lab on helper info":   {"HelperInfo", doc("HelperInfo", info, lab("sealed"))},
		"list on create":       {"CreateLab", doc("CreateLab", lab("sealed"), labs())},
		"missing lab":          {"VerifyLab", doc("VerifyLab")},
		"duplicate profile":    {"ListLabs", doc("ListLabs", labs(item(testProfile, testNamespace, "sealed"), item(testProfile, "egresslab-lab-ffffffffffffffff", "sealed")))},
		"deleted lab in list":  {"ListLabs", doc("ListLabs", labs(item(testProfile, testNamespace, "deleted")))},
		"malformed list entry": {"ListLabs", doc("ListLabs", labs(item("profile_x", testNamespace, "sealed")))},
		"error with ok":        {"CreateLab", doc("CreateLab", lab("sealed"), `"error": "x"`)},
		"code with ok":         {"CreateLab", doc("CreateLab", lab("sealed"), `"code": "LAB_BUSY"`)},
		"not JSON":             {"CreateLab", "helperctl: authorization denied"},
	}

	for name, tt := range bad {
		if _, err := decodeResponse([]byte(tt[1]), tt[0]); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestProviders(t *testing.T) {
	if _, err := New("remote", Options{}); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("remote: %v", err)
	}

	if _, err := New("bogus", Options{}); err == nil {
		t.Error("unknown runtime accepted")
	}

	if _, err := New("lima", Options{LimaInstance: "a b"}); err == nil {
		t.Error("unsafe Lima instance accepted")
	}

	lima, err := New("lima", Options{})
	if err != nil {
		t.Fatal(err)
	}

	if err := lima.Start(context.Background()); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("start: %v", err)
	}

	if err := lima.Stop(context.Background()); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("stop: %v", err)
	}

	got := strings.Join(limaLauncher{instance: "egresslab"}.args("verify-lab", testProfile, testNamespace), " ")
	if got != "shell --workdir / egresslab "+HelperctlPath+" verify-lab "+testProfile+" "+testNamespace {
		t.Errorf("lima args: %s", got)
	}

	if kind, err := DefaultKind(); err != nil || kind == "" {
		t.Errorf("default kind: %q %v", kind, err)
	}
}

func TestDecodeFailure(t *testing.T) {
	failure := func(code, message string) []byte {
		data, _ := json.Marshal(helperResponse{Version: 1, Code: code, Error: message})
		return data
	}

	for name, tt := range map[string]struct {
		data []byte
		code string
		ok   bool
	}{
		"coded refusal":         {failure(CodeLabBusy, "busy"), CodeLabBusy, true},
		"underlay unavailable":  {failure(CodeUnderlayUnavailable, "no route"), CodeUnderlayUnavailable, true},
		"unknown code":          {failure("NEW_CODE", "x"), CodeInternal, true},
		"whitespace message":    {failure(CodeLabBusy, " \n\t"), CodeLabBusy, true},
		"control characters":    {failure(CodeLabBusy, "\x1b[2J"), CodeLabBusy, true},
		"success is no failure": {[]byte(`{"version":1,"operation":"Ping","ok":true,"network_ready":false}`), "", false},
		"empty message":         {failure(CodeLabBusy, ""), "", false},
		"not JSON":              {[]byte("wsl: error"), "", false},
	} {
		err, ok := decodeFailure(tt.data)
		if ok != tt.ok || (ok && (ErrorCode(err) != tt.code || strings.TrimSpace(err.Error()) == tt.code+":")) {
			t.Errorf("%s: %v %t", name, err, ok)
		}
	}
}

func TestTunnelTransport(t *testing.T) {
	ctx := context.Background()
	launcher := &fakeLauncher{mode: "tunnel"}
	tr := newCommandProvider(launcher).Transport()

	stage, err := tr.StageInfo(ctx, testProfile)
	if err != nil || stage.StageID != testStageID || !stage.Compatible {
		t.Fatalf("stage: %+v %v", stage, err)
	}

	capability := control.LabCapability{Claims: control.LabClaims{Version: 1, Intent: control.LabIntent{
		Operation: "ConnectTunnel", ProfileID: testProfile, Namespace: testNamespace, StageID: testStageID,
	}}}

	before := len(launcher.calls)

	for _, stageID := range []string{"wgstage_ffffffffffffffffffffffffffffffff", "wgstage_x"} {
		if _, err := tr.ConnectTunnel(ctx, testProfile, testNamespace, stageID, capability); ErrorCode(err) != CodeInvalidRequest {
			t.Fatalf("stage %s: %v", stageID, err)
		}
	}

	createCapability := capabilityFor(testProfile)
	if _, err := tr.ConnectTunnel(ctx, testProfile, testNamespace, testStageID, createCapability); ErrorCode(err) != CodeInvalidRequest {
		t.Fatalf("CreateLab capability sent as ConnectTunnel: %v", err)
	}

	if len(launcher.calls) != before {
		t.Fatal("a mismatched request reached helperctl")
	}

	connected, err := tr.ConnectTunnel(ctx, testProfile, testNamespace, testStageID, capability)
	if err != nil || connected.State != control.LabTunnelConfigured {
		t.Fatalf("connect: %+v %v", connected, err)
	}

	// The capability travels on stdin, never in argv.
	last := launcher.calls[len(launcher.calls)-1]
	if strings.Join(last, " ") != "connect-tunnel "+testProfile+" "+testNamespace+" "+testStageID {
		t.Fatalf("helperctl arguments: %q", last)
	}

	verified, err := tr.VerifyLab(ctx, testProfile, testNamespace)
	if err != nil || verified.State != control.LabTunnelConfigured {
		t.Fatalf("verify: %+v %v", verified, err)
	}

	disconnected, err := tr.Disconnect(ctx, testProfile, testNamespace)
	if err != nil || disconnected.State != control.LabSealed {
		t.Fatalf("disconnect: %+v %v", disconnected, err)
	}

	faulted, err := newCommandProvider(&fakeLauncher{mode: "faulted"}).Transport().Disconnect(ctx, testProfile, testNamespace)
	if err != nil || faulted.State != control.LabFaulted {
		t.Fatalf("faulted disconnect: %+v %v", faulted, err)
	}

	if _, err := newCommandProvider(&fakeLauncher{mode: "missing-stage"}).Transport().StageInfo(ctx, testProfile); ErrorCode(err) != CodeStageNotFound {
		t.Fatalf("stage error code lost: %v", err)
	}

	for _, mode := range []string{"foreign-stage", "no-stage-metadata"} {
		if _, err := newCommandProvider(&fakeLauncher{mode: mode}).Transport().StageInfo(ctx, testProfile); err == nil {
			t.Errorf("%s accepted", mode)
		}
	}

	if _, err := newCommandProvider(&fakeLauncher{mode: "stage-on-connect"}).Transport().ConnectTunnel(ctx, testProfile, testNamespace, testStageID, capability); err == nil {
		t.Error("stage metadata accepted on ConnectTunnel")
	}
}

func TestStageConfigTransport(t *testing.T) {
	ctx := context.Background()
	launcher := &fakeLauncher{mode: "ok"}
	tr := newCommandProvider(launcher).Transport()
	config := []byte("[Interface]\nPrivateKey = c2VjcmV0LWtleS1tYXRlcmlhbC1uZXZlci1lY2hvZWQ=\n")

	capability := control.LabCapability{Claims: control.LabClaims{Version: 1, Intent: control.LabIntent{
		Operation: control.LabStageConfigOp, ProfileID: testProfile, ConfigSHA256: control.WireGuardConfigSHA256(config),
	}}}

	stage, err := tr.StageConfig(ctx, testProfile, config, capability)
	if err != nil || stage.StageID != testStageID || stage.ProfileID != testProfile {
		t.Fatalf("stage: %+v %v", stage, err)
	}

	if last := launcher.calls[len(launcher.calls)-1]; strings.Join(last, " ") != "stage-config "+testProfile {
		t.Fatalf("helperctl arguments: %q", last)
	}

	before := len(launcher.calls)
	other := []byte("[Interface]\nPrivateKey = other\n")

	for name, tc := range map[string]struct {
		profile    string
		config     []byte
		capability control.LabCapability
	}{
		"other bytes":       {testProfile, other, capability},
		"other profile":     {"profile_ffffffffffffffff", config, capability},
		"empty config":      {testProfile, nil, capability},
		"oversized config":  {testProfile, bytes.Repeat([]byte{'a'}, control.MaxWireGuardConfigBytes+1), capability},
		"create capability": {testProfile, config, capabilityFor(testProfile)},
	} {
		if _, err := tr.StageConfig(ctx, tc.profile, tc.config, tc.capability); ErrorCode(err) != CodeInvalidRequest {
			t.Errorf("%s: %v", name, err)
		}
	}

	if len(launcher.calls) != before {
		t.Fatal("a mismatched request reached helperctl")
	}

	for mode, code := range map[string]string{
		"old-helperctl":  CodeOperationDisabled,
		"old-helper":     CodeOperationDisabled,
		"config-refused": CodeConfigInvalid,
		"foreign-stage":  CodeInternal,
		"stage-with-lab": CodeInternal,
	} {
		_, err := newCommandProvider(&fakeLauncher{mode: mode}).Transport().StageConfig(ctx, testProfile, config, capability)
		if ErrorCode(err) != code || strings.Contains(fmt.Sprint(err), "PrivateKey") {
			t.Errorf("%s: %v", mode, err)
		}
	}
}

func TestProbeTransport(t *testing.T) {
	ctx := context.Background()

	capability := control.LabCapability{Claims: control.LabClaims{Version: 1, Intent: control.LabIntent{
		Operation: "PermitProbe", ProfileID: testProfile, Namespace: testNamespace, ProbeIPv4: control.LabProbeIPv4,
	}}}

	fake := &fakeLauncher{mode: "ok"}
	tr := newCommandProvider(fake).Transport()

	for name, intent := range map[string]control.LabIntent{
		"another destination": {Operation: "PermitProbe", ProfileID: testProfile, Namespace: testNamespace,
			ProbeIPv4: "8.8.8.8"},
		"another namespace": {Operation: "PermitProbe", ProfileID: testProfile, Namespace: "egresslab-lab-ffffffffffffffff",
			ProbeIPv4: control.LabProbeIPv4},
		"another operation": {Operation: "ConnectTunnel", ProfileID: testProfile, Namespace: testNamespace,
			ProbeIPv4: control.LabProbeIPv4},
	} {
		bad := capability
		bad.Claims.Intent = intent

		_, err := tr.ProbeEgress(ctx, testProfile, testNamespace, bad)
		if ErrorCode(err) != CodeInvalidRequest || len(fake.calls) != 0 {
			t.Fatalf("%s reached the launcher: %v", name, err)
		}
	}

	result, err := tr.ProbeEgress(ctx, testProfile, testNamespace, capability)
	if err != nil || result.IPv4.String() != "8.8.4.4" || result.Source != control.LabProbeSource || len(fake.calls) != 1 {
		t.Fatalf("probe: %+v %v", result, err)
	}

	want := []string{"probe-egress", testProfile, testNamespace}
	if args := fake.calls[0]; strings.Join(args, " ") != strings.Join(want, " ") {
		t.Fatalf("unexpected helperctl arguments: %q", args)
	}

	modes := []string{"probe-disabled", "probe-no-result", "probe-mismatch", "probe-private", "probe-with-lab"}
	for _, mode := range modes {
		f := &fakeLauncher{mode: mode}

		_, err := newCommandProvider(f).Transport().ProbeEgress(ctx, testProfile, testNamespace, capability)
		if err == nil || len(f.calls) != 1 {
			t.Fatalf("%s: invalid response accepted or retried: %v", mode, err)
		}

		if mode == "probe-disabled" && ErrorCode(err) != CodeOperationDisabled {
			t.Fatalf("operation disabled code lost: %v", err)
		}
	}
}

func TestMultiProbeTransport(t *testing.T) {
	ctx := context.Background()
	capability := control.LabCapability{Claims: control.LabClaims{Version: 1, HelperID: testHelperID,
		Nonce: transportTestNonce, Intent: control.LabIntent{Operation: control.LabMultiProbeV2Op, ProfileID: testProfile,
			Namespace: testNamespace, ProbeIPv4: "9.9.9.9", TunnelGeneration: transportTestGeneration}}}

	fake := &fakeLauncher{mode: "ok"}
	tr := newCommandProvider(fake).Transport()

	policy, err := tr.MultiProbePolicy(ctx)
	if err != nil || policy.Policy != control.LabMultiProbeV2Op || policy.IdentIPv4 != "9.9.9.9" ||
		len(fake.calls) != 1 || strings.Join(fake.calls[0], " ") != "multi-probe-policy" {
		t.Fatalf("policy discovery: %+v %v %v", policy, err, fake.calls)
	}

	for name, edit := range map[string]func(*control.LabIntent){
		"single-source operation": func(i *control.LabIntent) {
			i.Operation, i.ProbeIPv4, i.TunnelGeneration = "PermitProbe", control.LabProbeIPv4, ""
		},
		"V1 operation":       func(i *control.LabIntent) { i.Operation, i.TunnelGeneration = control.LabMultiProbeOp, "" },
		"V1 with generation": func(i *control.LabIntent) { i.Operation = control.LabMultiProbeOp },
		"missing generation": func(i *control.LabIntent) { i.TunnelGeneration = "" },
		"Cloudflare as pin":  func(i *control.LabIntent) { i.ProbeIPv4 = control.LabProbeIPv4 },
		"private pin":        func(i *control.LabIntent) { i.ProbeIPv4 = "10.0.0.1" },
		"other namespace":    func(i *control.LabIntent) { i.Namespace = "egresslab-lab-ffffffffffffffff" },
	} {
		bad := capability
		edit(&bad.Claims.Intent)

		if _, err := tr.ProbeEgressMulti(ctx, testProfile, testNamespace, bad); ErrorCode(err) != CodeInvalidRequest ||
			len(fake.calls) != 1 {
			t.Fatalf("%s reached the launcher: %v", name, err)
		}
	}

	info, err := tr.ProbeEgressMulti(ctx, testProfile, testNamespace, capability)
	if err != nil || info.IPv4.String() != "8.8.4.4" || info.TunnelGeneration != transportTestGeneration ||
		info.AttemptNonce != transportTestNonce || len(info.Sources) != 2 || len(fake.calls) != 2 {
		t.Fatalf("generation-bound result: %+v %v", info, err)
	}

	if strings.Join(fake.calls[1], " ") != strings.Join([]string{"probe-egress-multi", testProfile, testNamespace}, " ") {
		t.Fatalf("unexpected launcher arguments: %v", fake.calls[1])
	}

	for mode, code := range map[string]string{
		"multi-disabled":              CodeOperationDisabled,
		"multi-missing-result":        "",
		"multi-wrong-pin":             "",
		"multi-mismatch":              "",
		"multi-foreign-profile":       "",
		"multi-with-lab":              "",
		"multi-wrong-generation":      "",
		"multi-wrong-nonce":           "",
		"multi-v1-evidence":           "",
		"multi-v1-response":           "",
		"multi-failure-with-evidence": CodeRuntimeUnavailable,
		"multi-failure-with-null":     CodeRuntimeUnavailable,
	} {
		f := &fakeLauncher{mode: mode}

		result, err := newCommandProvider(f).Transport().ProbeEgressMulti(ctx, testProfile, testNamespace, capability)
		if err == nil || result.IPv4.IsValid() || result.Sources != nil || len(f.calls) != 1 ||
			(code != "" && ErrorCode(err) != code) {
			t.Fatalf("%s: response accepted, retried or misclassified: %v", mode, err)
		}
	}
}

func TestMultiProbeTargetTransport(t *testing.T) {
	ctx := context.Background()
	fake := &fakeLauncher{mode: "ok"}
	tr := newCommandProvider(fake).Transport()

	target, err := tr.MultiProbeTarget(ctx, testProfile, testNamespace)
	if err != nil || target.TunnelGeneration != transportTestGeneration || target.Policy != control.LabMultiProbeV2Op ||
		target.ProfileID != testProfile || target.Namespace != testNamespace || len(fake.calls) != 1 ||
		strings.Join(fake.calls[0], " ") != "multi-probe-target "+testProfile+" "+testNamespace {
		t.Fatalf("target discovery: %+v %v %v", target, err, fake.calls)
	}

	for _, args := range [][2]string{{"invalid-profile", testNamespace}, {testProfile, "../default"}} {
		if _, err := tr.MultiProbeTarget(ctx, args[0], args[1]); ErrorCode(err) != CodeInvalidRequest ||
			len(fake.calls) != 1 {
			t.Fatalf("invalid target request %v reached the launcher: %v", args, err)
		}
	}

	for mode, code := range map[string]string{
		"multi-disabled":                  CodeOperationDisabled,
		"multi-target-v1":                 CodeRuntimeUntrusted,
		"multi-target-missing-generation": CodeRuntimeUntrusted,
		"multi-target-foreign-profile":    CodeOwnershipMismatch,
		"multi-target-foreign-namespace":  CodeOwnershipMismatch,
		"multi-target-missing":            "",
		"multi-target-with-lab":           "",
		"multi-target-failure-with-null":  CodeRuntimeUnavailable,
	} {
		f := &fakeLauncher{mode: mode}

		result, err := newCommandProvider(f).Transport().MultiProbeTarget(ctx, testProfile, testNamespace)
		if err == nil || result != (control.LabMultiProbeTarget{}) || len(f.calls) != 1 ||
			(code != "" && ErrorCode(err) != code) {
			t.Fatalf("%s: target accepted, retried or misclassified: %v", mode, err)
		}
	}
}

func TestMultiProbePolicyTransportRefusals(t *testing.T) {
	for mode, code := range map[string]string{
		"multi-disabled":                 CodeOperationDisabled,
		"multi-invalid-policy":           CodeRuntimeUntrusted,
		"multi-unsupported-policy":       CodeRuntimeUntrusted,
		"multi-failure-with-policy":      CodeRuntimeUnavailable,
		"multi-failure-with-null-policy": CodeRuntimeUnavailable,
	} {
		fake := &fakeLauncher{mode: mode}

		result, err := newCommandProvider(fake).Transport().MultiProbePolicy(context.Background())
		if err == nil || result != (control.LabMultiProbePolicy{}) || len(fake.calls) != 1 ||
			(code != "" && ErrorCode(err) != code) {
			t.Fatalf("%s: policy accepted, retried or misclassified: %v", mode, err)
		}
	}
}

// decodeResponse checks the metadata itself, before any caller does.
func TestDecodeMultiProbeMetadata(t *testing.T) {
	policy := control.LabMultiProbePolicy{Policy: control.LabMultiProbeOp, IdentIPv4: "10.0.0.1", HelperID: testHelperID,
		RuntimeID: "runtime_0123456789abcdef0123456789abcdef", PublicKeySHA256: testFingerprint}
	rawPolicy, _ := json.Marshal(policy)

	now := time.Unix(1795500000, 0).UTC()
	evidence := control.LabMultiProbeInfo{ProfileID: testProfile, Namespace: testNamespace,
		IPv4: netip.MustParseAddr("8.8.4.4"), StartedAt: now, FinishedAt: now, ObservedAt: now, HandshakeAt: now}
	rawEvidence, _ := json.Marshal(evidence)

	for op, field := range map[string]string{
		control.LabMultiProbePolicyOp: `"multi_probe_policy":` + string(rawPolicy),
		control.LabMultiProbeOp:       `"multi_probe":` + string(rawEvidence),
	} {
		doc := `{"version":1,"operation":"` + op + `","ok":true,"network_ready":false,` + field + `}`
		if _, err := decodeResponse([]byte(doc), op); err == nil {
			t.Errorf("%s: invalid metadata decoded", op)
		}
	}
}

func TestDecodeGenerationProbeMetadata(t *testing.T) {
	now := time.Unix(1795500000, 0).UTC()
	ip := netip.MustParseAddr("8.8.4.4")
	evidence := control.LabMultiProbeInfo{ProfileID: testProfile, Namespace: testNamespace, IPv4: ip, StartedAt: now,
		FinishedAt: now, ObservedAt: now, HandshakeAt: now, TunnelGeneration: transportTestGeneration,
		AttemptNonce: transportTestNonce, Sources: []control.LabMultiProbeSourceInfo{
			{Source: control.LabProbeSource, DestinationIPv4: netip.MustParseAddr(control.LabProbeIPv4), IPv4: ip,
				ObservedAt: now},
			{Source: control.LabMultiProbeIdentSource, DestinationIPv4: netip.MustParseAddr("9.9.9.9"), IPv4: ip,
				ObservedAt: now},
		}}
	legacy := evidence
	legacy.TunnelGeneration, legacy.AttemptNonce = "", ""

	target := control.LabMultiProbeTarget{ProfileID: testProfile, Namespace: testNamespace,
		TunnelGeneration: transportTestGeneration, LabMultiProbePolicy: control.LabMultiProbePolicy{
			Policy: control.LabMultiProbeV2Op, IdentIPv4: "9.9.9.9", HelperID: testHelperID,
			RuntimeID: "runtime_0123456789abcdef0123456789abcdef", PublicKeySHA256: testFingerprint}}
	v1Target := target
	v1Target.Policy = control.LabMultiProbeOp

	field := func(key string, value any) string {
		raw, _ := json.Marshal(value)
		return `,"` + key + `":` + string(raw)
	}
	doc := func(op, fields string) []byte {
		return []byte(`{"version":1,"operation":"` + op + `","ok":true,"network_ready":false` + fields + `}`)
	}

	for _, tt := range []struct {
		name, op, fields string
		ok               bool
		code             string
	}{
		{"V2 evidence", control.LabMultiProbeV2Op, field("multi_probe", evidence), true, ""},
		{"V1 evidence", control.LabMultiProbeOp, field("multi_probe", legacy), true, ""},
		{"target", control.LabMultiProbeTargetOp, field("multi_probe_target", target), true, ""},
		{"V1 evidence for V2", control.LabMultiProbeV2Op, field("multi_probe", legacy), false, ""},
		{"V2 evidence for V1", control.LabMultiProbeOp, field("multi_probe", evidence), false, ""},
		{"V1 target", control.LabMultiProbeTargetOp, field("multi_probe_target", v1Target), false, CodeRuntimeUntrusted},
		{"target without metadata", control.LabMultiProbeTargetOp, "", false, ""},
		{"target with evidence", control.LabMultiProbeTargetOp,
			field("multi_probe_target", target) + field("multi_probe", evidence), false, ""},
		{"evidence with target", control.LabMultiProbeV2Op,
			field("multi_probe", evidence) + field("multi_probe_target", target), false, ""},
		{"target with policy", control.LabMultiProbeTargetOp,
			field("multi_probe_target", target) + field("multi_probe_policy", target.LabMultiProbePolicy), false, ""},
	} {
		_, err := decodeResponse(doc(tt.op, tt.fields), tt.op)
		if (err == nil) != tt.ok || (tt.code != "" && ErrorCode(err) != tt.code) {
			t.Errorf("%s: %v", tt.name, err)
		}
	}

	failure := `{"version":1,"operation":"","ok":false,"network_ready":false,"code":"LAB_FAULTED","error":"x"` +
		field("multi_probe_target", target) + `}`
	if _, ok := decodeFailure([]byte(failure)); ok {
		t.Fatal("failure document with a target accepted")
	}
}

func TestDecodeFailureRefusesFoldedMetadataKeys(t *testing.T) {
	for _, key := range []string{"Multi_Probe_Target", "MULTI_PROBE", "Lab", "ſtage", "HELPER_INFO", "LEASE"} {
		doc := `{"version":1,"operation":"","ok":false,"network_ready":false,"code":"AUTHORIZATION_DENIED",` +
			`"error":"x","` + key + `":null}`

		if _, err := decodeStrict([]byte(doc)); err != nil {
			t.Fatalf("%q: the decoder no longer folds field names: %v", key, err)
		}

		if err, ok := decodeFailure([]byte(doc)); ok {
			t.Errorf("%q: failure document with metadata accepted as %v", key, err)
		}
	}
}

func TestCandidateTransport(t *testing.T) {
	ctx := context.Background()

	intent, err := control.NewLabReserveEgressCandidateIntent(testProfile, testNamespace, "9.9.9.9",
		transportTestGeneration, transportEvidenceNonce)
	if err != nil {
		t.Fatal(err)
	}

	capability := control.LabCapability{
		Claims: control.LabClaims{Version: 1, HelperID: testHelperID, Nonce: transportTestNonce, Intent: intent},
	}

	fake := &fakeLauncher{mode: "ok"}
	transport := newCommandProvider(fake).Transport()

	receipt, err := transport.ReserveEgressCandidate(ctx, testProfile, testNamespace, capability)
	if err != nil || !receipt.MatchesCapability(capability) || receipt.IPv4.String() != "8.8.4.4" || len(fake.calls) != 1 {
		t.Fatalf("candidate transport failed: %+v %v", receipt, err)
	}

	if strings.Join(fake.calls[0], " ") != "reserve-egress-candidate "+testProfile+" "+testNamespace {
		t.Fatalf("unexpected candidate arguments: %v", fake.calls[0])
	}

	// Another signed operation, or a request for other arguments, never reaches the launcher.
	wrongOp := capability
	wrongOp.Claims.Intent.Operation = control.LabMultiProbeV2Op

	for name, call := range map[string]func() error{
		"other operation": func() error {
			_, err := transport.ReserveEgressCandidate(ctx, testProfile, testNamespace, wrongOp)
			return err
		},
		"other namespace": func() error {
			_, err := transport.ReserveEgressCandidate(ctx, testProfile, "egresslab-lab-ffffffffffffffff", capability)
			return err
		},
	} {
		if err := call(); ErrorCode(err) != CodeInvalidRequest || len(fake.calls) != 1 {
			t.Fatalf("%s reached the launcher: %v", name, err)
		}
	}

	// A valid receipt on another operation's response is refused too.
	if _, err := newCommandProvider(&fakeLauncher{mode: "multi-target-with-candidate"}).Transport().MultiProbeTarget(ctx,
		testProfile, testNamespace); err == nil {
		t.Fatal("candidate metadata accepted on a target response")
	}

	for _, mode := range []string{
		"candidate-disabled",
		"candidate-evidence-unavailable",
		"candidate-missing",
		"candidate-wrong-generation",
		"candidate-wrong-evidence",
		"candidate-wrong-nonce",
		"candidate-foreign-helper",
		"candidate-private-ip",
		"candidate-extended-ttl",
		"candidate-with-lab",
		"candidate-failure-with-null",
		"candidate-failure-with-candidate",
		"crash",
	} {
		t.Run(mode, func(t *testing.T) {
			f := &fakeLauncher{mode: mode}

			receipt, err := newCommandProvider(f).Transport().ReserveEgressCandidate(ctx, testProfile, testNamespace,
				capability)
			if err == nil || receipt.IPv4.IsValid() || len(f.calls) != 1 {
				t.Fatalf("candidate accepted or retried: %+v %v", receipt, err)
			}

			expected := CodeStateUncertain
			switch mode {
			case "candidate-disabled":
				expected = CodeOperationDisabled
			case "candidate-evidence-unavailable":
				expected = CodeEvidenceUnavailable
			}

			if ErrorCode(err) != expected {
				t.Fatalf("unexpected refusal: %v", err)
			}
		})
	}
}

func TestPreparedLeaseTransport(t *testing.T) {
	p := testPreparedLeaseReceipt()

	intent, err := control.NewLabPrepareEgressLeaseIntent(p.ProfileID, p.Namespace, p.IdentIPv4, p.TunnelGeneration,
		p.EvidenceNonce, p.ReservationNonce, p.RuntimeID, p.AuthorityID, p.ReservationID, p.IPv4.String())
	if err != nil {
		t.Fatal(err)
	}

	capability := control.LabCapability{
		Claims: control.LabClaims{Version: 1, Intent: intent, HelperID: p.HelperID, Nonce: p.PreparationNonce},
	}

	fake := &fakeLauncher{mode: "ok"}
	transport := newCommandProvider(fake).Transport()

	result, err := transport.PrepareEgressLease(context.Background(), testProfile, testNamespace, capability)
	if err != nil || !result.MatchesCapability(capability) || len(fake.calls) != 1 {
		t.Fatalf("preparation failed: %+v %v", result, err)
	}

	if strings.Join(fake.calls[0], " ") != "prepare-egress-lease "+testProfile+" "+testNamespace {
		t.Fatalf("incorrect helperctl arguments: %v", fake.calls[0])
	}

	wrongOp := capability
	wrongOp.Claims.Intent.Operation = control.LabReserveEgressCandidateOp

	for name, call := range map[string]func() error{
		"other operation": func() error {
			_, err := transport.PrepareEgressLease(context.Background(), testProfile, testNamespace, wrongOp)
			return err
		},
		"other namespace": func() error {
			_, err := transport.PrepareEgressLease(context.Background(), testProfile, "egresslab-lab-ffffffffffffffff", capability)
			return err
		},
	} {
		if err := call(); ErrorCode(err) != CodeInvalidRequest || len(fake.calls) != 1 {
			t.Fatalf("%s reached the launcher: %v", name, err)
		}
	}

	for _, mode := range []string{
		"prepare-disabled",
		"prepare-expired",
		"prepare-missing",
		"prepare-wrong-reservation",
		"prepare-wrong-nonce",
		"prepare-with-lab",
		"prepare-failure-with-null",
		"prepare-failure-with-lease",
		"crash",
	} {
		t.Run(mode, func(t *testing.T) {
			f := &fakeLauncher{mode: mode}

			result, err := newCommandProvider(f).Transport().PrepareEgressLease(context.Background(), testProfile,
				testNamespace, capability)

			expected := CodeStateUncertain
			switch mode {
			case "prepare-disabled":
				expected = CodeOperationDisabled
			case "prepare-expired":
				expected = CodeEvidenceUnavailable
			}

			if err == nil || ErrorCode(err) != expected || result.Valid() || len(f.calls) != 1 {
				t.Fatalf("invalid outcome: %+v %v", result, err)
			}
		})
	}
}

func TestPreparedLeaseResponseMetadata(t *testing.T) {
	p := testPreparedLeaseReceipt()

	raw, err := json.Marshal(helperResponse{Version: 1, Operation: control.LabPrepareEgressLeaseOp, OK: true, PreparedLease: &p})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := decodeResponse(raw, control.LabPrepareEgressLeaseOp); err != nil {
		t.Fatal(err)
	}

	expired := p
	expired.ExpiresAt = expired.ObservedAt.Add(61 * time.Second)

	for name, response := range map[string]helperResponse{
		"missing":       {Version: 1, Operation: control.LabPrepareEgressLeaseOp, OK: true},
		"network ready": {Version: 1, Operation: control.LabPrepareEgressLeaseOp, OK: true, NetworkReady: true, PreparedLease: &p},
		"with candidate": {Version: 1, Operation: control.LabPrepareEgressLeaseOp, OK: true, PreparedLease: &p,
			Candidate: &p.LabCandidateInfo},
		"extended TTL": {Version: 1, Operation: control.LabPrepareEgressLeaseOp, OK: true, PreparedLease: &expired},
	} {
		data, _ := json.Marshal(response)

		if _, err := decodeResponse(data, control.LabPrepareEgressLeaseOp); err == nil {
			t.Errorf("%s: invalid preparation metadata accepted", name)
		}
	}

	unsolicited, _ := json.Marshal(helperResponse{Version: 1, Operation: "Ping", OK: true, PreparedLease: &p})
	if _, err := decodeResponse(unsolicited, "Ping"); err == nil {
		t.Fatal("unsolicited prepared lease accepted")
	}
}

func TestLeaseInfoTransport(t *testing.T) {
	ctx := context.Background()
	fake := &fakeLauncher{mode: "ok"}
	tr := newCommandProvider(fake).Transport()

	lease, err := tr.LeaseInfo(ctx, testProfile, testNamespace)
	if err != nil || lease != testLease() || len(fake.calls) != 1 ||
		strings.Join(fake.calls[0], " ") != "lease-info "+testProfile+" "+testNamespace {
		t.Fatalf("lease read: %+v %v %v", lease, err, fake.calls)
	}

	unprepared, err := newCommandProvider(&fakeLauncher{mode: "lease-unprepared"}).Transport().LeaseInfo(ctx, testProfile,
		testNamespace)
	if err != nil || unprepared != (control.LabLeaseInfo{ProfileID: testProfile, Namespace: testNamespace}) {
		t.Fatalf("unprepared lease: %+v %v", unprepared, err)
	}

	for _, args := range [][2]string{{"invalid-profile", testNamespace}, {testProfile, "../default"}} {
		if _, err := tr.LeaseInfo(ctx, args[0], args[1]); ErrorCode(err) != CodeInvalidRequest || len(fake.calls) != 1 {
			t.Fatalf("invalid lease request %v reached the launcher: %v", args, err)
		}
	}

	for mode, code := range map[string]string{
		"lease-disabled":          CodeOperationDisabled,
		"lease-busy":              CodeLabBusy,
		"lease-without-ids":       CodeInternal,
		"lease-foreign-profile":   CodeOwnershipMismatch,
		"lease-foreign-namespace": CodeOwnershipMismatch,
		"lease-missing":           CodeInternal,
		"lease-with-lab":          CodeInternal,
		"lease-failure-with-null": CodeRuntimeUnavailable,
	} {
		f := &fakeLauncher{mode: mode}

		result, err := newCommandProvider(f).Transport().LeaseInfo(ctx, testProfile, testNamespace)
		if err == nil || result != (control.LabLeaseInfo{}) || len(f.calls) != 1 || ErrorCode(err) != code {
			t.Fatalf("%s: lease accepted, retried or misclassified: %v", mode, err)
		}
	}

	// What the start check of serve-endpoint and serve-socks sees from a runtime of an earlier build.
	_, err = newCommandProvider(&fakeLauncher{mode: "lease-old-helperctl"}).Transport().LeaseInfo(ctx, testProfile,
		testNamespace)
	if ErrorCode(err) != CodeInvalidRequest ||
		err.Error() != "INVALID_REQUEST: usage: egresslab-helperctl ping|helper-info|recover-scan|list-labs|multi-probe-policy" {
		t.Fatalf("old helperctl: %v", err)
	}

	_, err = newCommandProvider(&fakeLauncher{mode: "lease-disabled"}).Transport().LeaseInfo(ctx, testProfile, testNamespace)
	if err == nil || err.Error() != "OPERATION_DISABLED: operation not enabled" {
		t.Fatalf("old helper: %v", err)
	}
}

func TestLeaseInfoResponseMetadata(t *testing.T) {
	lease := testLease()
	unprepared := control.LabLeaseInfo{ProfileID: testProfile, Namespace: testNamespace}

	for _, l := range []control.LabLeaseInfo{lease, unprepared} {
		raw, _ := json.Marshal(helperResponse{Version: 1, Operation: "LeaseInfo", OK: true, Lease: &l})

		if _, err := decodeResponse(raw, "LeaseInfo"); err != nil {
			t.Fatalf("%+v: %v", l, err)
		}
	}

	unpreparedIDs := unprepared
	unpreparedIDs.ReservationID = lease.ReservationID

	stage := control.LabStageInfo{ProfileID: testProfile, StageID: testStageID, Compatible: true}
	labs := []control.LabInfo{{ProfileID: testProfile, Namespace: testNamespace, State: control.LabTunnelConfigured}}

	for name, tt := range map[string]struct {
		expected string
		response helperResponse
	}{
		"missing":          {"LeaseInfo", helperResponse{Version: 1, Operation: "LeaseInfo", OK: true}},
		"unprepared IDs":   {"LeaseInfo", helperResponse{Version: 1, Operation: "LeaseInfo", OK: true, Lease: &unpreparedIDs}},
		"network ready":    {"LeaseInfo", helperResponse{Version: 1, Operation: "LeaseInfo", OK: true, NetworkReady: true, Lease: &lease}},
		"with a lab list":  {"LeaseInfo", helperResponse{Version: 1, Operation: "LeaseInfo", OK: true, Lease: &lease, Labs: labs}},
		"with a stage":     {"LeaseInfo", helperResponse{Version: 1, Operation: "LeaseInfo", OK: true, Lease: &lease, Stage: &stage}},
		"on a stage":       {"StageInfo", helperResponse{Version: 1, Operation: "StageInfo", OK: true, Stage: &stage, Lease: &lease}},
		"on a lab list":    {"ListLabs", helperResponse{Version: 1, Operation: "ListLabs", OK: true, Labs: labs, Lease: &lease}},
		"on a ping":        {"Ping", helperResponse{Version: 1, Operation: "Ping", OK: true, Lease: &lease}},
		"other operation":  {"LeaseInfo", helperResponse{Version: 1, Operation: "StageInfo", OK: true, Lease: &lease}},
		"unprepared lease": {"Disconnect", helperResponse{Version: 1, Operation: "Disconnect", OK: true, Lease: &unprepared}},
	} {
		data, _ := json.Marshal(tt.response)

		if _, err := decodeResponse(data, tt.expected); err == nil {
			t.Errorf("%s: invalid lease metadata accepted", name)
		}
	}

	failure, _ := json.Marshal(helperResponse{Version: 1, Code: CodeLabBusy, Error: "x", Lease: &lease})
	if _, ok := decodeFailure(failure); ok {
		t.Fatal("failure document with a lease accepted")
	}
}

func TestRevokedLeaseTransport(t *testing.T) {
	receipt := testRevokedLeaseReceipt(t)
	if !receipt.Valid() {
		t.Fatal("invalid revocation receipt fixture")
	}

	capability := control.LabCapability{Claims: control.LabClaims{Version: 1, Intent: receipt.Intent,
		HelperID: receipt.HelperID, Nonce: receipt.RevocationNonce}}

	ctx := context.Background()
	fake := &fakeLauncher{mode: "ok"}
	tr := newCommandProvider(fake).Transport()

	result, err := tr.RevokeEgressLease(ctx, testProfile, testNamespace, capability)
	if err != nil || !result.MatchesCapability(capability) || len(fake.calls) != 1 {
		t.Fatalf("valid revocation failed: %+v %v", result, err)
	}

	if strings.Join(fake.calls[0], " ") != "revoke-egress-lease "+testProfile+" "+testNamespace {
		t.Fatalf("unexpected helperctl arguments: %v", fake.calls[0])
	}

	for name, call := range map[string]func() error{
		"preparation capability": func() error {
			wrong := capability
			wrong.Claims.Intent.Operation = control.LabPrepareEgressLeaseOp
			_, err := tr.RevokeEgressLease(ctx, testProfile, testNamespace, wrong)
			return err
		},
		"another profile": func() error {
			_, err := tr.RevokeEgressLease(ctx, "profile_ffffffffffffffff", testNamespace, capability)
			return err
		},
		"another namespace": func() error {
			_, err := tr.RevokeEgressLease(ctx, testProfile, "egresslab-lab-ffffffffffffffff", capability)
			return err
		},
	} {
		if err := call(); ErrorCode(err) != CodeInvalidRequest || len(fake.calls) != 1 {
			t.Fatalf("%s reached the launcher: %v", name, err)
		}
	}

	for mode, want := range map[string]string{
		"revoke-disabled":             CodeOperationDisabled,
		"revoke-denied":               CodeAuthorizationDenied,
		"revoke-uncertain":            CodeStateUncertain,
		"revoke-missing":              CodeStateUncertain,
		"revoke-not-retired":          CodeStateUncertain,
		"revoke-wrong-nonce":          CodeStateUncertain,
		"revoke-wrong-generation":     CodeStateUncertain,
		"revoke-with-lab":             CodeStateUncertain,
		"revoke-failure-with-null":    CodeStateUncertain,
		"revoke-failure-with-receipt": CodeStateUncertain,
		"crash":                       CodeStateUncertain,
	} {
		t.Run(mode, func(t *testing.T) {
			f := &fakeLauncher{mode: mode}

			result, err := newCommandProvider(f).Transport().RevokeEgressLease(ctx, testProfile, testNamespace, capability)
			if err == nil || ErrorCode(err) != want || result.Valid() || len(f.calls) != 1 {
				t.Fatalf("invalid response accepted or misclassified: %+v %v", result, err)
			}
		})
	}

	// The helper's own recovery advice survives the mapping to STATE_UNCERTAIN.
	_, err = newCommandProvider(&fakeLauncher{mode: "revoke-uncertain"}).Transport().RevokeEgressLease(ctx, testProfile,
		testNamespace, capability)
	if !strings.Contains(err.Error(), "keep the helper running") {
		t.Fatalf("the helper's advice was dropped: %v", err)
	}
}

func TestRevokedLeaseResponseMetadata(t *testing.T) {
	receipt := testRevokedLeaseReceipt(t)
	valid := helperResponse{Version: 1, Operation: control.LabRevokeEgressLeaseOp, OK: true, RevokedLease: &receipt}

	raw, _ := json.Marshal(valid)
	if _, err := decodeResponse(raw, control.LabRevokeEgressLeaseOp); err != nil {
		t.Fatal(err)
	}

	for name, mutate := range map[string]func(*helperResponse){
		"network ready":   func(r *helperResponse) { r.NetworkReady = true },
		"missing receipt": func(r *helperResponse) { r.RevokedLease = nil },
		"not retired": func(r *helperResponse) {
			bad := receipt
			bad.GenerationRetired = false
			r.RevokedLease = &bad
		},
		"extra preparation": func(r *helperResponse) {
			p := testPreparedLeaseReceipt()
			r.PreparedLease = &p
		},
		"with lab": func(r *helperResponse) {
			r.Lab = &control.LabInfo{ProfileID: testProfile, Namespace: testNamespace, State: control.LabSealed}
		},
	} {
		t.Run(name, func(t *testing.T) {
			bad := valid
			mutate(&bad)

			raw, _ := json.Marshal(bad)
			if _, err := decodeResponse(raw, control.LabRevokeEgressLeaseOp); err == nil {
				t.Fatal("invalid revocation metadata accepted")
			}
		})
	}

	unsolicited := valid
	unsolicited.Operation = "Ping"

	raw, _ = json.Marshal(unsolicited)
	if _, err := decodeResponse(raw, "Ping"); err == nil {
		t.Fatal("unsolicited retirement receipt accepted")
	}

	failure := `{"version":1,"operation":"","ok":false,"network_ready":false,"code":"AUTHORIZATION_DENIED","error":"x",` +
		`"Revoked_Lease":null}`
	if _, ok := decodeFailure([]byte(failure)); ok {
		t.Fatal("failure document with a receipt key accepted")
	}
}

func TestRecoveredGenerationResponseMetadata(t *testing.T) {
	receipt := testRevokedLeaseReceipt(t)

	intent, err := control.NewLabRecoverRetiredGenerationIntent(receipt.Intent, "helper_ffffffffffffffffffffffffffffffff")
	if err != nil {
		t.Fatal(err)
	}

	receipt.Intent = intent
	receipt.OriginalBootID = "11111111-2222-4333-8444-555555555555"
	receipt.CurrentBootID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

	response := helperResponse{
		Version:      1,
		Operation:    control.LabRecoverRetiredGenerationOp,
		OK:           true,
		RevokedLease: &receipt,
	}

	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := decodeResponse(raw, control.LabRecoverRetiredGenerationOp); err != nil {
		t.Fatal(err)
	}

	response.Operation = control.LabRevokeEgressLeaseOp

	raw, err = json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := decodeResponse(raw, control.LabRevokeEgressLeaseOp); err == nil {
		t.Fatal("recovery receipt accepted as normal revocation")
	}

	response.Operation = control.LabRecoverRetiredGenerationOp
	receipt.CurrentBootID = receipt.OriginalBootID

	raw, err = json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := decodeResponse(raw, control.LabRecoverRetiredGenerationOp); err == nil {
		t.Fatal("same-boot recovery receipt accepted")
	}
}

// More stderr than is kept never fails a command that succeeded, and a failure still names its first
// line.
func TestCommandTransportNoisyStderr(t *testing.T) {
	ctx := context.Background()

	info, err := newCommandProvider(&fakeLauncher{mode: "noisy"}).Transport().HelperInfo(ctx)
	if err != nil || info.HelperID != testHelperID {
		t.Fatalf("a successful command failed on its stderr: %v", err)
	}

	_, err = newCommandProvider(&fakeLauncher{mode: "noisy-crash"}).Transport().HelperInfo(ctx)
	if ErrorCode(err) != CodeRuntimeUnavailable || !strings.HasSuffix(err.Error(), ": wsl: first line of the runtime's noise") {
		t.Fatalf("noisy failure: %v", err)
	}
}

func TestHelperInfoReadsTheInterfaceLevel(t *testing.T) {
	ctx := context.Background()

	info, err := newCommandProvider(&fakeLauncher{mode: "no-legacy-info"}).Transport().HelperInfo(ctx)
	if err != nil || info.Interface != 1 || info.HelperID != testHelperID {
		t.Fatalf("a current helper takes one call: %+v %v", info, err)
	}

	info, err = newCommandProvider(&fakeLauncher{mode: "old-helper"}).Transport().HelperInfo(ctx)
	if err != nil || info.Interface != 0 || info.HelperID != testHelperID || info.PublicKeySHA256 != testFingerprint {
		t.Fatalf("an old helperctl reads as level 0: %+v %v", info, err)
	}

	info, err = newCommandProvider(&fakeLauncher{mode: "interim-helper"}).Transport().HelperInfo(ctx)
	if err != nil || info.Interface != 1 {
		t.Fatalf("a helperctl that printed the level in helper-info keeps it: %+v %v", info, err)
	}

	_, err = newCommandProvider(&fakeLauncher{mode: "interface-unavailable"}).Transport().HelperInfo(ctx)
	if ErrorCode(err) != CodeRuntimeUnavailable {
		t.Fatalf("only a usage refusal falls back: %v", err)
	}

	if !safeArg.MatchString("helper-interface") {
		t.Fatal("helper-interface does not pass safeArg")
	}
}

const testRestartedHelperID = "helper_ffffffffffffffffffffffffffffffff"

// A helperctl that refused helper-interface but printed the level in helper-info is asked
// helper-info alone, as long as the same helper answers with a level: the answer is the one the full
// sequence gives, in one process instead of two.
func TestHelperInfoRemembersAnInterimHelperctl(t *testing.T) {
	ctx := context.Background()
	launcher := &fakeLauncher{mode: "interim-helper"}
	transport := newCommandProvider(launcher).Transport()

	for _, step := range []struct {
		mode      string
		helper    string
		level     int
		processes []string
	}{
		{"interim-helper", testHelperID, 1, []string{"helper-interface", "helper-info"}},
		{"interim-helper", testHelperID, 1, []string{"helper-info"}},
		{"interim-helper", testHelperID, 1, []string{"helper-info"}},
		// Restarted: another helper ID.
		{"interim-restarted", testRestartedHelperID, 1, []string{"helper-info", "helper-interface", "helper-info"}},
		{"interim-restarted", testRestartedHelperID, 1, []string{"helper-info"}},
		// A newer helperctl: helper-info prints level 0, helper-interface answers.
		{"ok", testHelperID, 1, []string{"helper-info", "helper-interface"}},
		{"ok", testHelperID, 1, []string{"helper-interface"}},
		// A helperctl that refuses helper-info is asked helper-interface again.
		{"interim-helper", testHelperID, 1, []string{"helper-interface", "helper-info"}},
		{"no-helper-info", testHelperID, 1, []string{"helper-info", "helper-interface"}},
		{"no-helper-info", testHelperID, 1, []string{"helper-interface"}},
		// An old helperctl with no level anywhere is never remembered.
		{"interim-helper", testHelperID, 1, []string{"helper-interface", "helper-info"}},
		{"old-helper", testHelperID, 0, []string{"helper-info", "helper-interface", "helper-info"}},
		{"old-helper", testHelperID, 0, []string{"helper-interface", "helper-info"}},
	} {
		launcher.mode, launcher.calls = step.mode, nil

		info, err := transport.HelperInfo(ctx)
		if err != nil || info.HelperID != step.helper || info.Interface != step.level {
			t.Fatalf("%q: %+v %v", step.mode, info, err)
		}

		ran := []string{}
		for _, call := range launcher.calls {
			ran = append(ran, call[len(call)-1])
		}

		if !slices.Equal(ran, step.processes) {
			t.Fatalf("%q: ran %v, want %v", step.mode, ran, step.processes)
		}
	}
}

func TestAmbiguousHelperResponseIsNeverSuccess(t *testing.T) {
	ctx := context.Background()

	for _, mode := range []string{"repeated-ok", "repeated-failure"} {
		_, err := newCommandProvider(&fakeLauncher{mode: mode}).Transport().CreateLab(ctx, testProfile, capabilityFor(testProfile))
		if ErrorCode(err) != CodeInternal || !strings.Contains(err.Error(), "ambiguous helper response") {
			t.Errorf("%s: %v", mode, err)
		}
	}

	nested := `{"version":1,"operation":"CreateLab","ok":true,"network_ready":false,` +
		`"lab":{"profile_id":"a","Profile_ID":"b","namespace":"n","state":"sealed"}}`
	if _, err := decodeStrict([]byte(nested)); ErrorCode(err) != CodeInternal {
		t.Fatalf("a nested repeated key decoded: %v", err)
	}
}
