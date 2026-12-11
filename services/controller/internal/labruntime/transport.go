package labruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

const (
	maxResponseBytes = 64 * 1024
	maxStderrBytes   = 4096
	maxManagedLabs   = 8
)

// Some launchers (limactl shell) may hand arguments to a guest shell, so only plain tokens pass.
var safeArg = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

type helperResponse struct {
	Version      int                    `json:"version"`
	Operation    string                 `json:"operation"`
	OK           bool                   `json:"ok"`
	NetworkReady bool                   `json:"network_ready"`
	Code         string                 `json:"code,omitempty"`
	Error        string                 `json:"error,omitempty"`
	Info         *control.LabHelperInfo `json:"helper_info,omitempty"`
	Lab          *control.LabInfo       `json:"lab,omitempty"`
	Labs         []control.LabInfo      `json:"labs,omitempty"`
	Stage        *control.LabStageInfo  `json:"stage,omitempty"`
	Probe        *control.LabProbeInfo  `json:"probe,omitempty"`

	MultiProbe       *control.LabMultiProbeInfo    `json:"multi_probe,omitempty"`
	RouteProbe       *control.LabRouteProbeInfo    `json:"route_probe,omitempty"`
	MultiProbePolicy *control.LabMultiProbePolicy  `json:"multi_probe_policy,omitempty"`
	MultiProbeTarget *control.LabMultiProbeTarget  `json:"multi_probe_target,omitempty"`
	Candidate        *control.LabCandidateInfo     `json:"candidate,omitempty"`
	PreparedLease    *control.LabPreparedLeaseInfo `json:"prepared_lease,omitempty"`
	RevokedLease     *control.LabRevokedLeaseInfo  `json:"revoked_lease,omitempty"`
	Lease            *control.LabLeaseInfo         `json:"lease,omitempty"`
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		return 0, errors.New("helperctl output too large")
	}

	return b.buf.Write(p)
}

// truncatingBuffer keeps the first limit bytes and drops the rest without failing: stderr is only a
// diagnostic, and a write error there would fail a command that succeeded.
type truncatingBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *truncatingBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(room, len(p))])
	}

	return len(p), nil
}

type commandTransport struct {
	l launcher

	mu sync.Mutex
	// helperInfoOnly is a helper whose helperctl refused helper-interface while its helper-info still
	// carried the level: helper-info alone then answers the same, one process instead of two on every
	// CONNECT. A newer helperctl prints level 0 in helper-info, so 0, another helper or a refusal
	// starts over.
	helperInfoOnly string
}

func (t *commandTransport) run(ctx context.Context, expected string, input []byte, args ...string) (helperResponse, error) {
	for _, arg := range args {
		if !safeArg.MatchString(arg) {
			return helperResponse{}, errors.New("unsafe helperctl argument")
		}
	}

	cmd, err := t.l.command(ctx, args...)
	if err != nil {
		return helperResponse{}, err
	}
	if !secretenv.SafeForChild(cmd.Env) {
		return helperResponse{}, errUnsafeChildEnvironment
	}

	stdout := &limitedBuffer{limit: maxResponseBytes}
	stderr := &truncatingBuffer{limit: maxStderrBytes}

	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second

	if err := cmd.Run(); err != nil {
		// helperctl prints a coded failure document; anything else means the runtime itself failed.
		if refusal, ok := decodeFailure(stdout.buf.Bytes()); ok {
			return helperResponse{}, refusal
		}

		// The stderr of a call given input (a config, a capability) is never repeated: it could echo it.
		detail := ""
		if len(input) == 0 {
			detail = stderrDetail(stderr.buf.String())
		}

		return helperResponse{}, Errorf(CodeRuntimeUnavailable,
			fmt.Sprintf("%s: helperctl %s failed: %v%s", t.l.name(), args[0], err, detail))
	}

	return decodeResponse(stdout.buf.Bytes(), expected)
}

// stderrDetail keeps the first line of helperctl's error, without control characters.
func stderrDetail(stderr string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(stderr), "\n")
	line = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, line)

	if len(line) > 200 {
		line = line[:200]
	}

	if line == "" {
		return ""
	}

	return ": " + line
}

func decodeStrict(data []byte) (helperResponse, error) {
	if !json.Valid(data) {
		return helperResponse{}, Errorf(CodeInternal, "invalid helper response")
	}

	if err := control.RejectRepeatedKeys(data); err != nil {
		return helperResponse{}, Errorf(CodeInternal, "ambiguous helper response")
	}

	var resp helperResponse

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&resp); err != nil {
		return helperResponse{}, Errorf(CodeInternal, "invalid helper response")
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return helperResponse{}, Errorf(CodeInternal, "trailing helper response")
	}

	return resp, nil
}

// metadataKeys may not appear in a failure document at all, not even as null: helperctl omits them.
// Matched like encoding/json matches field names, case-insensitively.
var metadataKeys = []string{
	"helper_info", "lab", "labs", "stage", "probe", "multi_probe", "route_probe", "multi_probe_policy", "multi_probe_target",
	"candidate", "prepared_lease", "revoked_lease", "lease",
}

func hasMetadataKey(data []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return true
	}

	for field := range fields {
		for _, key := range metadataKeys {
			if strings.EqualFold(field, key) {
				return true
			}
		}
	}

	return false
}

// decodeFailure reads helperctl's failure document. Unknown codes become INTERNAL.
func decodeFailure(data []byte) (error, bool) {
	resp, err := decodeStrict(data)
	if err != nil || hasMetadataKey(data) ||
		resp.Version != 1 || resp.OK || resp.NetworkReady || resp.Error == "" ||
		resp.Info != nil || resp.Lab != nil || resp.Labs != nil || resp.Stage != nil || resp.Probe != nil ||
		resp.MultiProbe != nil || resp.RouteProbe != nil || resp.MultiProbePolicy != nil || resp.MultiProbeTarget != nil ||
		resp.Candidate != nil || resp.PreparedLease != nil || resp.RevokedLease != nil || resp.Lease != nil {
		return nil, false
	}

	code := resp.Code
	if !helperCodes[code] {
		code = CodeInternal
	}

	message := strings.TrimPrefix(stderrDetail(resp.Error), ": ")
	if message == "" {
		message = "helper refused the request"
	}

	return Errorf(code, message), true
}

func decodeResponse(data []byte, expected string) (helperResponse, error) {
	resp, err := decodeStrict(data)
	if err != nil {
		return helperResponse{}, err
	}

	if resp.Version != 1 || resp.Operation != expected || !resp.OK || resp.NetworkReady || resp.Error != "" || resp.Code != "" {
		return helperResponse{}, errors.New("unexpected helper response")
	}

	if (expected == "HelperInfo") != (resp.Info != nil) || (resp.Info != nil && !resp.Info.Valid()) {
		return helperResponse{}, errors.New("unexpected helper identity metadata")
	}

	routeStage := expected == control.LabRouteStageInfo || expected == control.LabRouteStageOp
	stage := expected == "StageInfo" || expected == control.LabStageConfigOp || routeStage
	if stage != (resp.Stage != nil) || (resp.Stage != nil && (!resp.Stage.Valid() || routeStage != (resp.Stage.Role != ""))) {
		return helperResponse{}, errors.New("unexpected WireGuard stage metadata")
	}

	if (expected == "PermitProbe") != (resp.Probe != nil) || (resp.Probe != nil && !resp.Probe.Valid()) {
		return helperResponse{}, errors.New("unexpected managed probe metadata")
	}

	if (expected == control.LabMultiProbePolicyOp) != (resp.MultiProbePolicy != nil) {
		return helperResponse{}, errors.New("unexpected multi-source policy metadata")
	}

	// Well-formed, but a policy this controller does not accept (a newer version, say).
	if resp.MultiProbePolicy != nil && (!resp.MultiProbePolicy.Valid() || resp.MultiProbePolicy.Policy == control.LabRouteProbeOp) {
		return helperResponse{}, Errorf(CodeRuntimeUntrusted, "unsupported or invalid multi-source policy")
	}

	multiProbe := expected == control.LabMultiProbeOp || expected == control.LabMultiProbeV2Op
	if multiProbe != (resp.MultiProbe != nil) || (resp.MultiProbe != nil && !resp.MultiProbe.Valid()) {
		return helperResponse{}, errors.New("unexpected managed multi-source probe metadata")
	}

	if resp.MultiProbe != nil && (resp.MultiProbe.TunnelGeneration != "") != (expected == control.LabMultiProbeV2Op) {
		return helperResponse{}, errors.New("multi-source evidence version mismatch")
	}

	if (expected == control.LabRouteProbeOp) != (resp.RouteProbe != nil) {
		return helperResponse{}, errors.New("unexpected combined route evidence")
	}

	routeTarget := expected == control.LabRouteProbeTargetOp
	if (expected == control.LabMultiProbeTargetOp || routeTarget) != (resp.MultiProbeTarget != nil) {
		return helperResponse{}, errors.New("unexpected multi-source target metadata")
	}

	if resp.MultiProbeTarget != nil && (!resp.MultiProbeTarget.Valid() || routeTarget != (resp.MultiProbeTarget.Policy == control.LabRouteProbeOp)) {
		return helperResponse{}, Errorf(CodeRuntimeUntrusted, "invalid generation-bound target")
	}

	routeCandidate := expected == control.LabReserveRouteEgressCandidateOp
	if (expected == control.LabReserveEgressCandidateOp || routeCandidate) != (resp.Candidate != nil) {
		return helperResponse{}, errors.New("unexpected egress candidate metadata")
	}

	if resp.Candidate != nil && (!resp.Candidate.Valid() || routeCandidate != (resp.Candidate.Policy == control.LabRouteProbeOp)) {
		return helperResponse{}, errors.New("invalid egress candidate metadata")
	}

	if (expected == control.LabPrepareEgressLeaseOp) != (resp.PreparedLease != nil) {
		return helperResponse{}, errors.New("unexpected prepared lease metadata")
	}

	if resp.PreparedLease != nil && !resp.PreparedLease.Valid() {
		return helperResponse{}, errors.New("invalid prepared lease metadata")
	}

	retirement := expected == control.LabRevokeEgressLeaseOp || expected == control.LabRecoverRetiredGenerationOp
	if retirement != (resp.RevokedLease != nil) {
		return helperResponse{}, errors.New("unexpected revoked lease metadata")
	}

	if resp.RevokedLease != nil && (!resp.RevokedLease.Valid() || resp.RevokedLease.Intent.Operation != expected) {
		return helperResponse{}, errors.New("invalid revoked lease metadata")
	}

	if (expected == "LeaseInfo") != (resp.Lease != nil) || (resp.Lease != nil && !resp.Lease.Valid()) {
		return helperResponse{}, errors.New("unexpected lease metadata")
	}

	switch expected {
	case "HelperInfo", "Ping", labAuthorizeCheckOp, "StageInfo", control.LabStageConfigOp, control.LabRouteStageInfo,
		control.LabRouteStageOp, "PermitProbe", control.LabMultiProbePolicyOp, control.LabMultiProbeOp,
		control.LabMultiProbeV2Op, control.LabMultiProbeTargetOp, control.LabReserveEgressCandidateOp,
		control.LabRouteProbeOp, control.LabRouteProbeTargetOp, control.LabReserveRouteEgressCandidateOp, "LeaseInfo",
		control.LabPrepareEgressLeaseOp, control.LabRevokeEgressLeaseOp, control.LabRecoverRetiredGenerationOp:
		if resp.Lab != nil || resp.Labs != nil {
			return helperResponse{}, errors.New("unexpected lab metadata")
		}

	case "ListLabs":
		if resp.Lab != nil || !validLabList(resp.Labs) {
			return helperResponse{}, errors.New("invalid managed lab list")
		}

	default:
		if resp.Labs != nil || resp.Lab == nil {
			return helperResponse{}, errors.New("unexpected lab metadata")
		}
	}

	return resp, nil
}

func validLabList(labs []control.LabInfo) bool {
	if len(labs) > maxManagedLabs {
		return false
	}

	profiles := make(map[string]bool)
	namespaces := make(map[string]bool)

	for _, lab := range labs {
		if !control.ValidProfileID(lab.ProfileID) ||
			!control.ValidLabNamespace(lab.Namespace) ||
			!control.ValidLabTopology(lab.Topology) || (lab.State == control.LabSealed && lab.Topology != "") ||
			(lab.State != control.LabSealed && lab.State != control.LabFaulted && lab.State != control.LabTunnelConfigured) ||
			profiles[lab.ProfileID] ||
			namespaces[lab.Namespace] {
			return false
		}

		profiles[lab.ProfileID] = true
		namespaces[lab.Namespace] = true
	}

	return true
}

func checkLab(lab *control.LabInfo, profileID, namespace string, states ...string) (control.LabInfo, error) {
	if lab == nil ||
		lab.ProfileID != profileID ||
		!control.ValidLabNamespace(lab.Namespace) ||
		!control.ValidLabTopology(lab.Topology) || ((lab.State == control.LabSealed || lab.State == control.LabDeleted) && lab.Topology != "") ||
		!slices.Contains(states, lab.State) ||
		(namespace != "" && lab.Namespace != namespace) {
		return control.LabInfo{}, errors.New("helper returned a mismatched lab")
	}

	return *lab, nil
}

func (t *commandTransport) ping(ctx context.Context) error {
	_, err := t.run(ctx, "Ping", nil, "ping")
	return err
}

func (t *commandTransport) HelperInfo(ctx context.Context) (control.LabHelperInfo, error) {
	t.mu.Lock()
	known := t.helperInfoOnly
	t.mu.Unlock()

	if known != "" {
		resp, err := t.run(ctx, "HelperInfo", nil, "helper-info")

		switch {
		case ErrorCode(err) == CodeInvalidRequest:
		case err != nil:
			return control.LabHelperInfo{}, err
		case resp.Info.HelperID == known && resp.Info.Interface > 0:
			return *resp.Info, nil
		}
	}

	resp, err := t.run(ctx, "HelperInfo", nil, "helper-interface")
	refused := ErrorCode(err) == CodeInvalidRequest
	if refused {
		resp, err = t.run(ctx, "HelperInfo", nil, "helper-info")
	}

	if err != nil {
		return control.LabHelperInfo{}, err
	}

	t.mu.Lock()
	t.helperInfoOnly = ""
	if refused && resp.Info.Interface > 0 {
		t.helperInfoOnly = resp.Info.HelperID
	}
	t.mu.Unlock()

	return *resp.Info, nil
}

func (t *commandTransport) ListLabs(ctx context.Context) ([]control.LabInfo, error) {
	resp, err := t.run(ctx, "ListLabs", nil, "list-labs")
	if err != nil {
		return nil, err
	}

	return resp.Labs, nil
}

// CreateLab sends the capability on stdin only. It never retries: after an error the result is
// uncertain, and ListLabs shows whether the lab exists.
func (t *commandTransport) CreateLab(ctx context.Context, profileID string, capability control.LabCapability) (control.LabInfo, error) {
	if !control.ValidProfileID(profileID) ||
		capability.Claims.Intent != (control.LabIntent{Operation: "CreateLab", ProfileID: profileID}) {
		return control.LabInfo{}, Errorf(CodeInvalidRequest, "invalid CreateLab request")
	}

	payload, err := json.Marshal(capability)
	if err != nil {
		return control.LabInfo{}, err
	}
	defer clear(payload)

	resp, err := t.run(ctx, "CreateLab", payload, "create-lab", profileID)
	if err != nil {
		return control.LabInfo{}, err
	}

	return checkLab(resp.Lab, profileID, "", control.LabSealed)
}

func (t *commandTransport) VerifyLab(ctx context.Context, profileID, namespace string) (control.LabInfo, error) {
	return t.existingLab(ctx, "VerifyLab", "verify-lab", profileID, namespace, control.LabSealed, control.LabTunnelConfigured)
}

func (t *commandTransport) DeleteLab(ctx context.Context, profileID, namespace string) (control.LabInfo, error) {
	return t.existingLab(ctx, "DeleteLab", "delete-lab", profileID, namespace, control.LabDeleted)
}

func (t *commandTransport) existingLab(ctx context.Context, op, command, profileID, namespace string, states ...string) (control.LabInfo, error) {
	if !control.ValidProfileID(profileID) || !control.ValidLabNamespace(namespace) {
		return control.LabInfo{}, fmt.Errorf("invalid %s request", op)
	}

	resp, err := t.run(ctx, op, nil, command, profileID, namespace)
	if err != nil {
		return control.LabInfo{}, err
	}

	return checkLab(resp.Lab, profileID, namespace, states...)
}
