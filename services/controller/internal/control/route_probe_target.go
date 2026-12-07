package control

import "errors"

// ErrRouteProbeTargetInvalid identifies a refused double-hop target.
var ErrRouteProbeTargetInvalid = errors.New("invalid double-hop probe target")

// validateDoubleHopProbeTarget checks the identity of a configured route. A valid target grants no
// probe, lease or reservation authority.
func validateDoubleHopProbeTarget(
	profile RoutingProfile,
	binding RuntimeBinding,
	info LabHelperInfo,
	lab LabInfo,
	target LabMultiProbeTarget,
) error {
	if !routeSigningAllowed(profile, info) || !info.Valid() || !info.AuthorizationConfigured {
		return ErrRouteProbeTargetInvalid
	}
	if err := validateConfiguredProbeBinding(profile, binding, info, lab); err != nil {
		return errors.Join(ErrRouteProbeTargetInvalid, err)
	}
	// Matches validates the generation and policy before comparing the target with the helper and binding.
	if lab.Topology != TopologyDoubleHop || target.Topology != lab.Topology || !target.Matches(info, binding) {
		return ErrRouteProbeTargetInvalid
	}
	return nil
}
