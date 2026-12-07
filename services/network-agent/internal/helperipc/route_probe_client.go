package helperipc

import (
	"context"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// ReadRouteProbeTarget discovers the provisioned combined probe policy for a configured route.
func ReadRouteProbeTarget(ctx context.Context, socketPath, profileID, namespace string) (Response, error) {
	intent := helperauth.Intent{Operation: OpRouteProbeTarget, ProfileID: profileID, Namespace: namespace}
	if !validMultiProbeTargetIntent(&intent) {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid route probe target"}
	}
	return callRequest(ctx, socketPath, Request{Version: Version, Operation: intent.Operation, Intent: &intent})
}

// ProbeEgressRoute requests combined diagnostic evidence using the signed route probe policy.
func ProbeEgressRoute(ctx context.Context, socketPath, profileID, namespace string,
	capability helperauth.SignedCapability,
) (Response, error) {
	claims := capability.Claims
	intent, err := helperauth.NewRouteProbeIntent(profileID, namespace, claims.Intent.ProbeIPv4, claims.Intent.TunnelGeneration)
	if err != nil || claims.Intent != intent {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid route probe capability"}
	}
	return callRequest(ctx, socketPath, Request{Version: Version, Operation: intent.Operation,
		Intent: &intent, Capability: &capability})
}
