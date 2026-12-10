// Command egresslab-helperctl is the unprivileged client of the privileged network helper. It
// prints each response as JSON. On failure it exits 1 and still prints a JSON response whose
// "code" says why. A capability is read from stdin only, never from argv.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperipc"
	"github.com/VanChung369/egresslab/services/network-agent/internal/strictjson"
)

const (
	maxCapabilityBytes = 8192
	maxStageInputBytes = 32 * 1024

	callTimeout = 135 * time.Second

	// A probe's worst case (failed probe plus independent cleanups) is longer than other operations.
	probeCallTimeout = 200 * time.Second
)

// stageInput is stage-config's stdin: the config travels base64-encoded beside its capability.
type stageInput struct {
	Capability helperauth.SignedCapability `json:"capability"`
	Config     []byte                      `json:"config"`
}

// socketPath is a variable only so tests can point it at a socket that does not exist.
var socketPath = helperipc.SocketPath

var readOnlyOperations = map[string]string{
	"ping":               helperipc.OpPing,
	"helper-info":        helperipc.OpHelperInfo,
	"helper-interface":   helperipc.OpHelperInfo,
	"recover-scan":       helperipc.OpRecoverScan,
	"list-labs":          helperipc.OpListLabs,
	"multi-probe-policy": helperipc.OpMultiProbePolicy,
}

func main() {
	if runtime.GOOS != "linux" {
		fail(invalid("helperctl requires Linux"))
	}

	if err := agent.RequireUnprivilegedAgent(); err != nil {
		fail(invalid(err.Error()))
	}

	// A stream writes frames and raw bytes to stdout, never the JSON failure document.
	if len(os.Args) == 2 && os.Args[1] == "proxy-stream" {
		if err := runProxyStream(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "helperctl:", err)
			os.Exit(1)
		}

		return
	}

	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fail(err)
	}
}

func commandTimeout(command string) time.Duration {
	switch command {
	case "probe-egress", "probe-egress-multi", "probe-egress-route":
		return probeCallTimeout
	default:
		return callTimeout
	}
}

func invalid(message string) error {
	return &helperipc.Error{Code: helperipc.CodeInvalidRequest, Message: message}
}

func fail(err error) {
	writeFailure(os.Stdout, err)
	fmt.Fprintln(os.Stderr, "helperctl:", err)
	os.Exit(1)
}

func writeFailure(w io.Writer, err error) {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")

	_ = encoder.Encode(helperipc.Response{
		Version: helperipc.Version,
		Code:    helperipc.ErrorCode(err),
		Error:   err.Error(),
	})
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return usageError()
	}

	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout(args[0]))
	defer cancel()

	var result helperipc.Response
	var err error

	switch args[0] {
	case "ping", "helper-info", "helper-interface", "recover-scan", "list-labs", "multi-probe-policy":
		if len(args) != 1 {
			return usageError()
		}

		result, err = helperipc.Call(ctx, socketPath, readOnlyOperations[args[0]])

	case "create-lab":
		if len(args) != 2 || !helperauth.ValidProfileID(args[1]) {
			return usageError()
		}

		capability, readErr := readCapability(stdin)
		if readErr != nil {
			return readErr
		}

		result, err = helperipc.CreateSealedLab(ctx, socketPath, args[1], capability)

	case "authorize-provisioning":
		if len(args) != 1 {
			return usageError()
		}

		capability, readErr := readCapability(stdin)
		if readErr != nil {
			return readErr
		}

		intent := helperauth.Intent{Operation: helperauth.OpProvisioningCheck}
		result, err = helperipc.CheckCapability(ctx, socketPath, intent, capability)

	case "connect-tunnel":
		if len(args) != 4 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) ||
			!helperauth.ValidStageID(args[3]) {
			return usageError()
		}

		capability, readErr := readCapability(stdin)
		if readErr != nil {
			return readErr
		}

		result, err = helperipc.ConnectTunnel(ctx, socketPath, args[1], args[2], args[3], capability)

	case "connect-route":
		if len(args) != 5 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) ||
			!helperauth.ValidStageID(args[3]) || !helperauth.ValidStageID(args[4]) || args[3] == args[4] {
			return usageError()
		}
		capability, readErr := readCapability(stdin)
		if readErr != nil {
			return readErr
		}
		result, err = helperipc.ConnectRoute(ctx, socketPath, args[1], args[2], args[3], args[4], capability)

	case "probe-egress":
		// No destination, URL or port argument: the helper probes only its fixed endpoint.
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) {
			return usageError()
		}

		capability, readErr := readCapability(stdin)
		if readErr != nil {
			return readErr
		}

		result, err = helperipc.ProbeEgress(ctx, socketPath, args[1], args[2], capability)

	case "multi-probe-target", "route-probe-target":
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) {
			return usageError()
		}

		if args[0] == "route-probe-target" {
			result, err = helperipc.ReadRouteProbeTarget(ctx, socketPath, args[1], args[2])
		} else {
			result, err = helperipc.ReadMultiProbeTarget(ctx, socketPath, args[1], args[2])
		}

	case "probe-egress-multi", "probe-egress-route":
		// The signed intent names the generation and the pin.
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) {
			return usageError()
		}

		capability, readErr := readCapability(stdin)
		if readErr != nil {
			return readErr
		}

		if args[0] == "probe-egress-route" {
			result, err = helperipc.ProbeEgressRoute(ctx, socketPath, args[1], args[2], capability)
		} else {
			result, err = helperipc.ProbeEgressMultiV2(ctx, socketPath, args[1], args[2], capability)
		}

	case "reserve-egress-candidate", "reserve-route-egress-candidate":
		// The address comes from the helper's evidence; the signed intent names everything else.
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) {
			return usageError()
		}

		capability, readErr := readCapability(stdin)
		if readErr != nil {
			return readErr
		}

		if args[0] == "reserve-route-egress-candidate" {
			result, err = helperipc.ReserveRouteEgressCandidate(ctx, socketPath, args[1], args[2], capability)
		} else {
			result, err = helperipc.ReserveEgressCandidate(ctx, socketPath, args[1], args[2], capability)
		}

	case "prepare-egress-lease":
		// The authority, reservation and address are in the signed capability, never in argv.
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) {
			return usageError()
		}

		capability, readErr := readCapability(stdin)
		if readErr != nil {
			return readErr
		}

		result, err = helperipc.PrepareEgressLease(ctx, socketPath, args[1], args[2], capability)

	case "revoke-egress-lease":
		// Signed only; there is no unsigned revocation by reservation ID. It releases nothing durable.
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) {
			return usageError()
		}

		capability, readErr := readCapability(stdin)
		if readErr != nil {
			return readErr
		}

		result, err = helperipc.RevokeEgressLease(ctx, socketPath, args[1], args[2], capability)

	case "disconnect":
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) {
			return usageError()
		}

		result, err = helperipc.DisconnectTunnel(ctx, socketPath, args[1], args[2])

	case "stage-info":
		if len(args) != 2 || !helperauth.ValidProfileID(args[1]) {
			return usageError()
		}

		result, err = helperipc.ReadStageInfo(ctx, socketPath, args[1])

	case "route-stage-info":
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidRouteStageRole(args[2]) {
			return usageError()
		}
		result, err = helperipc.ReadRouteStageInfo(ctx, socketPath, args[1], args[2])

	case "stage-config":
		if len(args) != 2 || !helperauth.ValidProfileID(args[1]) {
			return usageError()
		}

		input, readErr := readStageInput(stdin)
		if readErr != nil {
			return readErr
		}

		result, err = helperipc.StageWireGuardConfig(ctx, socketPath, args[1], input.Config, input.Capability)
		clear(input.Config)

	case "route-stage-config":
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidRouteStageRole(args[2]) {
			return usageError()
		}
		input, readErr := readStageInput(stdin)
		if readErr != nil {
			return readErr
		}
		result, err = helperipc.StageRouteWireGuardConfig(ctx, socketPath, args[1], args[2], input.Config, input.Capability)
		clear(input.Config)

	case "lease-info":
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) {
			return usageError()
		}

		result, err = helperipc.ReadLeaseInfo(ctx, socketPath, args[1], args[2])

	case "verify-lab", "delete-lab":
		if len(args) != 3 || !helperauth.ValidProfileID(args[1]) || !helperauth.ValidLabNamespace(args[2]) {
			return usageError()
		}

		if args[0] == "verify-lab" {
			result, err = helperipc.VerifySealedLab(ctx, socketPath, args[1], args[2])
		} else {
			result, err = helperipc.DeleteSealedLab(ctx, socketPath, args[1], args[2])
		}

	default:
		return usageError()
	}

	if err != nil {
		return err
	}

	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")

	return encoder.Encode(shaped(args[0], result))
}

// shaped keeps helper-info in the shape controllers before the interface level decode strictly:
// only helper-interface prints the level.
func shaped(command string, result helperipc.Response) helperipc.Response {
	if command == "helper-info" && result.Info != nil {
		info := *result.Info
		info.Interface = 0
		result.Info = &info
	}

	return result
}

func readCapability(r io.Reader) (helperauth.SignedCapability, error) {
	var capability helperauth.SignedCapability

	data, err := io.ReadAll(io.LimitReader(r, maxCapabilityBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxCapabilityBytes {
		return capability, invalid("invalid capability input")
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&capability); err != nil {
		return capability, invalid("invalid capability JSON")
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return capability, invalid("trailing capability data")
	}

	if strictjson.RejectRepeatedKeys(data) != nil {
		return helperauth.SignedCapability{}, invalid("invalid capability JSON")
	}

	return capability, nil
}

// readStageInput never echoes its input: every refusal is a fixed message.
func readStageInput(r io.Reader) (stageInput, error) {
	var input stageInput

	data, err := io.ReadAll(io.LimitReader(r, maxStageInputBytes+1))
	defer clear(data)

	if err != nil || len(data) == 0 || len(data) > maxStageInputBytes {
		return stageInput{}, invalid("invalid stage input")
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	var extra any
	if decoder.Decode(&input) != nil || !errors.Is(decoder.Decode(&extra), io.EOF) || strictjson.RejectRepeatedKeys(data) != nil {
		clear(input.Config)
		return stageInput{}, invalid("invalid stage input JSON")
	}

	if len(input.Config) == 0 || len(input.Config) > helperipc.MaxStagedConfigBytes {
		clear(input.Config)
		return stageInput{}, invalid("WireGuard config missing or larger than 16 KiB")
	}

	return input, nil
}

func usageError() error {
	return invalid("usage: egresslab-helperctl ping|helper-info|helper-interface|recover-scan|list-labs|multi-probe-policy\n" +
		"       egresslab-helperctl create-lab PROFILE_ID < capability.json\n" +
		"       egresslab-helperctl authorize-provisioning < capability.json\n" +
		"       egresslab-helperctl stage-info PROFILE_ID\n" +
		"       egresslab-helperctl route-stage-info PROFILE_ID entry|exit\n" +
		"       egresslab-helperctl stage-config PROFILE_ID < {\"capability\":...,\"config\":\"<base64>\"}\n" +
		"       egresslab-helperctl verify-lab PROFILE_ID NAMESPACE\n" +
		"       egresslab-helperctl delete-lab PROFILE_ID NAMESPACE\n" +
		"       egresslab-helperctl connect-tunnel PROFILE_ID NAMESPACE STAGE_ID < capability.json\n" +
		"       egresslab-helperctl route-stage-config PROFILE_ID entry|exit < stage-request.json\n" +
		"       egresslab-helperctl connect-route PROFILE_ID NAMESPACE ENTRY_STAGE_ID EXIT_STAGE_ID < capability.json\n" +
		"       egresslab-helperctl disconnect PROFILE_ID NAMESPACE\n" +
		"       egresslab-helperctl multi-probe-target PROFILE_ID NAMESPACE\n" +
		"       egresslab-helperctl route-probe-target PROFILE_ID NAMESPACE\n" +
		"       egresslab-helperctl lease-info PROFILE_ID NAMESPACE\n" +
		"       egresslab-helperctl probe-egress PROFILE_ID NAMESPACE < capability.json\n" +
		"       egresslab-helperctl probe-egress-multi PROFILE_ID NAMESPACE < capability.json\n" +
		"       egresslab-helperctl reserve-egress-candidate PROFILE_ID NAMESPACE < capability.json\n" +
		"       egresslab-helperctl probe-egress-route PROFILE_ID NAMESPACE < capability.json\n" +
		"       egresslab-helperctl reserve-route-egress-candidate PROFILE_ID NAMESPACE < capability.json\n" +
		"       egresslab-helperctl prepare-egress-lease PROFILE_ID NAMESPACE < capability.json\n" +
		"       egresslab-helperctl revoke-egress-lease PROFILE_ID NAMESPACE < capability.json\n" +
		"       egresslab-helperctl proxy-stream < capability frame, then stream frames")
}
