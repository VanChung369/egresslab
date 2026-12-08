package control

import (
	"errors"
	"time"
)

const (
	LabRouteProbeOp = "PermitRouteProbeV1"
	// Discovery must confirm operation support in addition to the interface level.
	LabRouteProbeInterface   = 4
	LabRouteMonitorInterface = 5
	LabRouteTrafficInterface = 6
)

// NewLabRouteProbeIntent must match the helper's signed route probe intent.
func NewLabRouteProbeIntent(profileID, namespace, identPin, generation string) (LabIntent, error) {
	if !ValidProfileID(profileID) || !ValidLabNamespace(namespace) || !ValidLabMultiProbePin(identPin) ||
		!ValidLabTunnelGeneration(generation) {
		return LabIntent{}, errors.New("invalid route probe intent")
	}
	return LabIntent{
		Operation:        LabRouteProbeOp,
		ProfileID:        profileID,
		Namespace:        namespace,
		ProbeIPv4:        identPin,
		TunnelGeneration: generation,
	}, nil
}

func mintPermitRouteProbe(signer LabSigner, profile RoutingProfile, binding RuntimeBinding, info LabHelperInfo,
	lab LabInfo, target LabMultiProbeTarget, now time.Time,
) (LabCapability, error) {
	if info.Interface < LabRouteProbeInterface {
		return LabCapability{}, errors.New("helper does not support combined route evidence")
	}
	if target.Policy != LabRouteProbeOp {
		return LabCapability{}, ErrRouteProbeTargetInvalid
	}
	if err := validateDoubleHopProbeTarget(profile, binding, info, lab, target); err != nil {
		return LabCapability{}, err
	}
	intent, err := NewLabRouteProbeIntent(profile.ID, binding.Namespace, target.IdentIPv4, target.TunnelGeneration)
	if err != nil {
		return LabCapability{}, err
	}
	return mintLabCapability(signer, intent, info, now)
}
