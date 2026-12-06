package labruntime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func (t *commandTransport) StageInfo(ctx context.Context, profileID string) (control.LabStageInfo, error) {
	if !control.ValidProfileID(profileID) {
		return control.LabStageInfo{}, Errorf(CodeInvalidRequest, "invalid profile ID")
	}

	resp, err := t.run(ctx, "StageInfo", nil, "stage-info", profileID)
	if err != nil {
		return control.LabStageInfo{}, err
	}

	if resp.Stage.ProfileID != profileID {
		return control.LabStageInfo{}, errors.New("helper returned a mismatched stage")
	}

	return *resp.Stage, nil
}

func (t *commandTransport) RouteStageInfo(ctx context.Context, profileID, role string) (control.LabStageInfo, error) {
	if !control.ValidProfileID(profileID) || !control.ValidRouteStageRole(role) {
		return control.LabStageInfo{}, Errorf(CodeInvalidRequest, "invalid route stage request")
	}
	resp, err := t.run(ctx, control.LabRouteStageInfo, nil, "route-stage-info", profileID, role)
	if err != nil {
		return control.LabStageInfo{}, err
	}
	if resp.Stage.ProfileID != profileID || resp.Stage.Role != role {
		return control.LabStageInfo{}, errors.New("helper returned a mismatched route stage")
	}
	return *resp.Stage, nil
}

// StageConfig sends the capability and the config on stdin only, never in argv. It never retries.
func (t *commandTransport) StageConfig(
	ctx context.Context,
	profileID string,
	config []byte,
	capability control.LabCapability,
) (control.LabStageInfo, error) {
	expected := control.LabIntent{
		Operation:    control.LabStageConfigOp,
		ProfileID:    profileID,
		ConfigSHA256: control.WireGuardConfigSHA256(config),
	}

	return t.stageConfig(ctx, expected, config, capability, "stage-config", profileID)
}

func (t *commandTransport) StageRouteConfig(ctx context.Context, profileID, role string, config []byte,
	capability control.LabCapability) (control.LabStageInfo, error) {
	if !control.ValidRouteStageRole(role) {
		return control.LabStageInfo{}, Errorf(CodeInvalidRequest, "invalid route stage role")
	}
	expected := control.LabIntent{
		Operation: control.LabRouteStageOp, ProfileID: profileID, ConfigSHA256: control.WireGuardConfigSHA256(config), StageRole: role,
	}
	return t.stageConfig(ctx, expected, config, capability, "route-stage-config", profileID, role)
}

func (t *commandTransport) stageConfig(ctx context.Context, expected control.LabIntent, config []byte,
	capability control.LabCapability, args ...string) (control.LabStageInfo, error) {
	profileID := expected.ProfileID
	if !control.ValidProfileID(profileID) || len(config) == 0 || len(config) > control.MaxWireGuardConfigBytes ||
		capability.Claims.Intent != expected {
		return control.LabStageInfo{}, Errorf(CodeInvalidRequest, "invalid WireGuard config request")
	}

	payload, err := json.Marshal(struct {
		Capability control.LabCapability `json:"capability"`
		Config     []byte                `json:"config"`
	}{capability, config})
	if err != nil {
		return control.LabStageInfo{}, err
	}
	defer clear(payload)

	resp, err := t.run(ctx, expected.Operation, payload, args...)

	// A helperctl before interface 2 has no stage-config and answers with its usage.
	var refusal *Error
	if errors.As(err, &refusal) && refusal.Code == CodeInvalidRequest && strings.HasPrefix(refusal.Message, "usage:") {
		return control.LabStageInfo{}, Errorf(CodeOperationDisabled, "the runtime's helper tools predate WireGuard import")
	}

	if err != nil {
		return control.LabStageInfo{}, err
	}

	if resp.Stage.ProfileID != profileID || resp.Stage.Role != expected.StageRole {
		return control.LabStageInfo{}, errors.New("helper returned a mismatched stage")
	}

	return *resp.Stage, nil
}

// LeaseInfo sends no capability.
func (t *commandTransport) LeaseInfo(ctx context.Context, profileID, namespace string) (control.LabLeaseInfo, error) {
	if !control.ValidProfileID(profileID) || !control.ValidLabNamespace(namespace) {
		return control.LabLeaseInfo{}, Errorf(CodeInvalidRequest, "invalid lease request")
	}

	resp, err := t.run(ctx, "LeaseInfo", nil, "lease-info", profileID, namespace)
	if err != nil {
		return control.LabLeaseInfo{}, err
	}

	if resp.Lease.ProfileID != profileID || resp.Lease.Namespace != namespace {
		return control.LabLeaseInfo{}, Errorf(CodeOwnershipMismatch, "helper returned a different lab's lease")
	}

	return *resp.Lease, nil
}

// ConnectTunnel sends the capability on stdin only, for the exact intent it signs, and never retries.
func (t *commandTransport) ConnectTunnel(
	ctx context.Context,
	profileID, namespace, stageID string,
	capability control.LabCapability,
) (control.LabInfo, error) {
	expected := control.LabIntent{Operation: "ConnectTunnel", ProfileID: profileID, Namespace: namespace, StageID: stageID}

	if !control.ValidProfileID(profileID) || !control.ValidLabNamespace(namespace) || !control.ValidStageID(stageID) ||
		capability.Claims.Intent != expected {
		return control.LabInfo{}, Errorf(CodeInvalidRequest, "invalid ConnectTunnel request")
	}

	payload, err := json.Marshal(capability)
	if err != nil {
		return control.LabInfo{}, err
	}
	defer clear(payload)

	resp, err := t.run(ctx, "ConnectTunnel", payload, "connect-tunnel", profileID, namespace, stageID)
	if err != nil {
		return control.LabInfo{}, err
	}

	lab, err := checkLab(resp.Lab, profileID, namespace, control.LabTunnelConfigured)
	if err == nil && lab.Topology != "" {
		return control.LabInfo{}, errors.New("ConnectTunnel returned a double-hop route")
	}
	return lab, err
}

func (t *commandTransport) ConnectRoute(ctx context.Context, profileID, namespace, entryID, exitID string,
	capability control.LabCapability) (control.LabInfo, error) {
	expected := control.LabIntent{
		Operation: control.LabConnectRouteOp, ProfileID: profileID, Namespace: namespace, EntryStageID: entryID, ExitStageID: exitID,
	}
	if !control.ValidProfileID(profileID) || !control.ValidLabNamespace(namespace) || !control.ValidStageID(entryID) ||
		!control.ValidStageID(exitID) || entryID == exitID || capability.Claims.Intent != expected {
		return control.LabInfo{}, Errorf(CodeInvalidRequest, "invalid route connect request")
	}
	payload, err := json.Marshal(capability)
	if err != nil {
		return control.LabInfo{}, err
	}
	defer clear(payload)

	resp, err := t.run(ctx, expected.Operation, payload, "connect-route", profileID, namespace, entryID, exitID)
	if err != nil {
		return control.LabInfo{}, err
	}
	lab, err := checkLab(resp.Lab, profileID, namespace, control.LabTunnelConfigured)
	if err == nil && lab.Topology != control.TopologyDoubleHop {
		return control.LabInfo{}, errors.New("ConnectRoute returned a different topology")
	}
	return lab, err
}

// Disconnect keeps the namespace. A faulted answer means the tunnel is gone but the lab must be
// deleted, never reused.
func (t *commandTransport) Disconnect(ctx context.Context, profileID, namespace string) (control.LabInfo, error) {
	return t.existingLab(ctx, "Disconnect", "disconnect", profileID, namespace, control.LabSealed, control.LabFaulted)
}
