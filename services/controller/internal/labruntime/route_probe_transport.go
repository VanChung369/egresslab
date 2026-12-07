package labruntime

import (
	"context"
	"encoding/json"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

var _ control.RouteReservationTransport = (*commandTransport)(nil)

func (t *commandTransport) RouteProbeTarget(ctx context.Context, profileID, namespace string) (control.LabMultiProbeTarget, error) {
	return t.readProbeTarget(ctx, profileID, namespace, control.LabRouteProbeTargetOp, "route-probe-target")
}

func (t *commandTransport) ProbeEgressRoute(ctx context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabRouteProbeInfo, error) {
	signed := capability.Claims.Intent
	expected, err := control.NewLabRouteProbeIntent(profileID, namespace, signed.ProbeIPv4, signed.TunnelGeneration)
	if err != nil || signed != expected {
		return control.LabRouteProbeInfo{}, Errorf(CodeInvalidRequest, "invalid route probe capability")
	}
	payload, err := json.Marshal(capability)
	if err != nil {
		return control.LabRouteProbeInfo{}, err
	}
	defer clear(payload)

	sentAt := time.Now()
	resp, err := t.run(ctx, expected.Operation, payload, "probe-egress-route", profileID, namespace)
	if err != nil {
		return control.LabRouteProbeInfo{}, err
	}
	if resp.RouteProbe == nil || !resp.RouteProbe.ValidForCapability(capability, sentAt, time.Now()) {
		return control.LabRouteProbeInfo{}, Errorf(CodeStateUncertain, "helper returned mismatched combined route evidence")
	}
	return *resp.RouteProbe, nil
}

func (t *commandTransport) ReserveRouteEgressCandidate(ctx context.Context, profileID, namespace string,
	capability control.LabCapability,
) (control.LabCandidateInfo, error) {
	signed := capability.Claims.Intent
	expected, err := control.NewLabReserveRouteEgressCandidateIntent(profileID, namespace, signed.ProbeIPv4,
		signed.TunnelGeneration, signed.EvidenceNonce)
	if err != nil || signed != expected {
		return control.LabCandidateInfo{}, Errorf(CodeInvalidRequest, "invalid route candidate capability")
	}
	return t.reserveCandidate(ctx, expected, capability, "reserve-route-egress-candidate")
}
