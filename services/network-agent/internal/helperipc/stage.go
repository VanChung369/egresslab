package helperipc

import (
	"context"
	"errors"
	"regexp"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// OpStageInfo reads metadata only: never the endpoint, keys or config.
const OpStageInfo = "StageInfo"
const OpRouteStageInfo = "RouteStageInfoV1"

var (
	ErrStageNotFound = errors.New("WireGuard stage not found")
	stageInfoPattern = regexp.MustCompile(`^wgstage_[0-9a-f]{32}$`)

	// ErrUnderlayUnavailable: the TunnelBackend refused a connect before any kernel change, because
	// the endpoint or the route to it is unavailable. Like ErrStageNotFound, the lab stays sealed.
	ErrUnderlayUnavailable = errors.New("tunnel underlay unavailable")
)

type StageInfo struct {
	ProfileID  string `json:"profile_id"`
	StageID    string `json:"stage_id"`
	Compatible bool   `json:"vpn_lab_compatible"`
	Role       string `json:"stage_role,omitempty"`
}

// StageReader returns ErrStageNotFound when the profile has no stage.
type StageReader func(profileID string) (StageInfo, error)
type RouteStageReader func(profileID, role string) (StageInfo, error)

func validStageIntent(in *helperauth.Intent) bool {
	return in != nil &&
		in.Operation == OpStageInfo &&
		helperauth.ValidProfileID(in.ProfileID) &&
		in.Namespace == "" &&
		in.StageID == "" &&
		in.ProbeIPv4 == "" &&
		in.TunnelGeneration == "" &&
		in.EvidenceNonce == "" &&
		in.ConfigSHA256 == "" &&
		!in.HasRouteStageFields() &&
		!in.HasLeaseFields()
}

func validRouteStageIntent(in *helperauth.Intent) bool {
	if in == nil || in.Operation != OpRouteStageInfo || !helperauth.ValidRouteStageRole(in.StageRole) {
		return false
	}
	stage := *in
	stage.Operation, stage.StageRole = OpStageInfo, ""
	return validStageIntent(&stage)
}

func validStageInfo(info *StageInfo, profileID string) bool {
	return info != nil &&
		info.ProfileID == profileID &&
		helperauth.ValidProfileID(info.ProfileID) &&
		stageInfoPattern.MatchString(info.StageID)
}

func validStageResponse(req Request, resp Response) bool {
	if !resp.OK {
		return resp.Stage == nil
	}

	switch req.Operation {
	case OpStageInfo:
		return validStageIntent(req.Intent) && validStageInfo(resp.Stage, req.Intent.ProfileID) && resp.Stage.Role == ""
	case OpRouteStageInfo:
		return validRouteStageIntent(req.Intent) && validStageInfo(resp.Stage, req.Intent.ProfileID) &&
			resp.Stage.Role == req.Intent.StageRole
	case helperauth.OpStageWireGuardConfig, helperauth.OpStageRouteWireGuard:
		return validStageConfigRequest(req) && validStageInfo(resp.Stage, req.Intent.ProfileID) &&
			resp.Stage.Role == req.Intent.StageRole
	default:
		return resp.Stage == nil
	}
}

func ReadRouteStageInfo(ctx context.Context, socketPath, profileID, role string) (Response, error) {
	intent := helperauth.Intent{Operation: OpRouteStageInfo, ProfileID: profileID, StageRole: role}
	if !validRouteStageIntent(&intent) {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid route stage request"}
	}
	return callRequest(ctx, socketPath, Request{Version: Version, Operation: intent.Operation, Intent: &intent})
}

func ReadStageInfo(ctx context.Context, socketPath, profileID string) (Response, error) {
	if !helperauth.ValidProfileID(profileID) {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid profile ID"}
	}

	return callRequest(ctx, socketPath, Request{
		Version:   Version,
		Operation: OpStageInfo,
		Intent:    &helperauth.Intent{Operation: OpStageInfo, ProfileID: profileID},
	})
}
