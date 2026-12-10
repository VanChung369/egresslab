package helperipc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const MaxStagedConfigBytes = 16 * 1024

// ErrConfigRefused: the config is not one the managed tunnel can use. The stager keeps nothing, and
// the profile's previous stage stays.
var ErrConfigRefused = errors.New("WireGuard config refused")

// ConfigStager replaces the profile's stage in the managed vault with config. It neither keeps nor
// clears config.
type ConfigStager func(profileID string, config []byte) (StageInfo, error)
type RouteConfigStager func(profileID, role string, config []byte) (StageInfo, error)

func ConfigSHA256(config []byte) string {
	sum := sha256.Sum256(config)
	return hex.EncodeToString(sum[:])
}

func validStageConfigRequest(req Request) bool {
	return req.Version == Version &&
		req.Intent != nil &&
		req.Operation == req.Intent.Operation &&
		helperauth.ValidStageConfigIntent(*req.Intent) &&
		len(req.Config) > 0 &&
		len(req.Config) <= MaxStagedConfigBytes &&
		ConfigSHA256(req.Config) == req.Intent.ConfigSHA256
}

// stageConfig stages a config only while the profile has no lab, so no tunnel uses the stage while it
// changes; the new stage ID makes connect capabilities signed for the old one useless. The profile's
// guard keeps a CreateLab out until the stage is written.
func (l *LabLifecycle) stageConfig(req Request, v *helperauth.Verifier, stage ConfigStager) (StageInfo, error) {
	if l == nil || stage == nil || !validStageConfigRequest(req) {
		return StageInfo{}, errLabInvalid
	}

	if v == nil || req.Capability == nil {
		return StageInfo{}, errLabAuthorization
	}

	profileID := req.Intent.ProfileID

	release, acquired := l.tryLockProfileOperationMode(profileID, profileOperationMetadata)
	if !acquired {
		return StageInfo{}, errLabBusy
	}
	defer release()

	if l.safety.isClosed() {
		return StageInfo{}, errLabUnavailable
	}

	if l.safety.creationBlocked() {
		return StageInfo{}, errLabUncertain
	}

	if _, exists := l.labs.get(profileID); exists {
		return StageInfo{}, errLabExists
	}

	if err := l.safety.commitAuthorization(func() error {
		if err := v.VerifyAndConsume(*req.Capability, *req.Intent); err != nil {
			return fmt.Errorf("%w: %w", errLabAuthorization, err)
		}

		return nil
	}); err != nil {
		return StageInfo{}, err
	}

	info, err := stage(profileID, req.Config)
	if err != nil {
		return StageInfo{}, err
	}

	if !validStageInfo(&info, profileID) || info.Role != req.Intent.StageRole {
		return StageInfo{}, errors.New("invalid stage metadata")
	}

	return info, nil
}

// olderHelperRefusedConfig: a helper before interface 2 cannot parse the config field, so it answers
// an invalid frame without naming the operation.
func olderHelperRefusedConfig(req Request, resp Response) bool {
	return (req.Operation == helperauth.OpStageWireGuardConfig || req.Operation == helperauth.OpStageRouteWireGuard ||
		req.Operation == helperauth.OpConnectRoute || req.Operation == OpRouteStageInfo) &&
		resp.Version == Version && !resp.OK && !resp.NetworkReady &&
		resp.Operation == "" && resp.Code == CodeInvalidRequest && resp.Error == "invalid request frame" &&
		len(resp.Items) == 0 && resp.Info == nil && resp.Lab == nil && len(resp.Labs) == 0 &&
		resp.Stage == nil && resp.Probe == nil && resp.MultiProbe == nil && resp.RouteProbe == nil && resp.MultiProbePolicy == nil &&
		resp.MultiProbeTarget == nil && resp.Candidate == nil && resp.PreparedLease == nil && resp.RevokedLease == nil &&
		resp.Lease == nil
}

// The capability signs the config's SHA-256.
func StageWireGuardConfig(
	ctx context.Context,
	socketPath string,
	profileID string,
	config []byte,
	capability helperauth.SignedCapability,
) (Response, error) {
	intent := helperauth.Intent{
		Operation:    helperauth.OpStageWireGuardConfig,
		ProfileID:    profileID,
		ConfigSHA256: ConfigSHA256(config),
	}

	return stageWireGuardConfig(ctx, socketPath, intent, config, capability)
}

func StageRouteWireGuardConfig(ctx context.Context, socketPath, profileID, role string, config []byte,
	capability helperauth.SignedCapability) (Response, error) {
	intent := helperauth.Intent{
		Operation: helperauth.OpStageRouteWireGuard, ProfileID: profileID, StageRole: role, ConfigSHA256: ConfigSHA256(config),
	}
	return stageWireGuardConfig(ctx, socketPath, intent, config, capability)
}

func stageWireGuardConfig(ctx context.Context, socketPath string, intent helperauth.Intent, config []byte,
	capability helperauth.SignedCapability) (Response, error) {
	req := Request{Version: Version, Operation: intent.Operation, Intent: &intent, Capability: &capability, Config: config}

	if !validStageConfigRequest(req) {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid WireGuard config request"}
	}

	return callRequest(ctx, socketPath, req)
}
