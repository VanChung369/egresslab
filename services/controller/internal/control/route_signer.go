package control

import (
	"errors"
	"time"
)

const (
	LabRouteInterface   = 3
	LabRouteStageOp     = "StageRouteWireGuardConfigV1"
	LabRouteStageInfo   = "RouteStageInfoV1"
	LabConnectRouteOp   = "ConnectRouteV1"
	RouteStageRoleEntry = "entry"
	RouteStageRoleExit  = "exit"
)

func ValidRouteStageRole(role string) bool {
	return role == RouteStageRoleEntry || role == RouteStageRoleExit
}

func (p RoutingProfile) DirectDoubleHop() bool {
	return p.Route.Topology == TopologyDoubleHop && p.Route.Transport == TransportDirect && !p.Route.ProviderMultiHop
}

func (p RoutingProfile) MatchesLabTopology(topology string) bool {
	return (p.SingleHop() && topology == "") || (p.DirectDoubleHop() && topology == TopologyDoubleHop)
}

func routeSigningAllowed(p RoutingProfile, info LabHelperInfo) bool {
	return p.DirectDoubleHop() && ValidProfileID(p.ID) && p.UniqueIPRequired && p.KillSwitchRequired &&
		p.Status == ProfileUnconfigured && p.TunnelID == "" && info.Interface >= LabRouteInterface
}

func MintCreateRouteLab(signer LabSigner, profile RoutingProfile, info LabHelperInfo, now time.Time) (LabCapability, error) {
	if !routeSigningAllowed(profile, info) {
		return LabCapability{}, errors.New("profile or runtime does not satisfy double-hop policy")
	}
	return mintLabCapability(signer, LabIntent{Operation: "CreateLab", ProfileID: profile.ID}, info, now)
}

func MintRouteStageConfig(signer LabSigner, profile RoutingProfile, role string, config []byte, info LabHelperInfo,
	now time.Time) (LabCapability, error) {
	if !routeSigningAllowed(profile, info) || !ValidRouteStageRole(role) || len(config) == 0 || len(config) > MaxWireGuardConfigBytes {
		return LabCapability{}, errors.New("invalid route stage request")
	}
	return mintLabCapability(signer, LabIntent{
		Operation: LabRouteStageOp, ProfileID: profile.ID, ConfigSHA256: WireGuardConfigSHA256(config), StageRole: role,
	}, info, now)
}

func MintConnectRoute(signer LabSigner, profile RoutingProfile, binding RuntimeBinding, info LabHelperInfo,
	entry, exit LabStageInfo, now time.Time) (LabCapability, error) {
	if !routeSigningAllowed(profile, info) {
		return LabCapability{}, errors.New("profile or runtime does not satisfy double-hop policy")
	}
	if binding.ProfileID != profile.ID || !ValidRuntimeID(binding.RuntimeID) || binding.RuntimeID != info.RuntimeID ||
		!ValidLabNamespace(binding.Namespace) || binding.HelperEpoch != info.HelperID {
		return LabCapability{}, errors.New("profile runtime binding is stale or mismatched")
	}
	if !entry.Valid() || !exit.Valid() || entry.ProfileID != profile.ID || exit.ProfileID != profile.ID ||
		!entry.Compatible || !exit.Compatible || entry.Role != RouteStageRoleEntry || exit.Role != RouteStageRoleExit ||
		entry.StageID == exit.StageID {
		return LabCapability{}, errors.New("invalid or incompatible route stages")
	}
	return mintLabCapability(signer, LabIntent{
		Operation: LabConnectRouteOp, ProfileID: profile.ID, Namespace: binding.Namespace,
		EntryStageID: entry.StageID, ExitStageID: exit.StageID,
	}, info, now)
}
