package control

import (
	"errors"
	"strings"
	"testing"
	"time"
)

type routeProbeTargetFixture struct {
	profile RoutingProfile
	binding RuntimeBinding
	helper  LabHelperInfo
	lab     LabInfo
	target  LabMultiProbeTarget
}

func newRouteProbeTargetFixture() routeProbeTargetFixture {
	_, profile, info, binding, lab, policy := multiProbeFixture()
	profile.Route = RouteDefinition{Topology: TopologyDoubleHop, Transport: TransportDirect}
	info.Interface = LabRouteInterface
	lab.Topology = TopologyDoubleHop
	policy.Policy = LabMultiProbeV2Op

	return routeProbeTargetFixture{
		profile: profile,
		binding: binding,
		helper:  info,
		lab:     lab,
		target: LabMultiProbeTarget{
			ProfileID:           profile.ID,
			Namespace:           binding.Namespace,
			TunnelGeneration:    testLabGenerationA,
			Topology:            TopologyDoubleHop,
			LabMultiProbePolicy: policy,
		},
	}
}

func (f routeProbeTargetFixture) validate() error {
	return validateDoubleHopProbeTarget(f.profile, f.binding, f.helper, f.lab, f.target)
}

func TestDoubleHopProbeTarget(t *testing.T) {
	fixture := newRouteProbeTargetFixture()
	if err := fixture.validate(); err != nil {
		t.Fatalf("valid target refused: %v", err)
	}

	for name, mutate := range map[string]func(*routeProbeTargetFixture){
		"single-hop profile":    func(f *routeProbeTargetFixture) { f.profile.Route = RouteDefinition{} },
		"unsupported transport": func(f *routeProbeTargetFixture) { f.profile.Route.Transport = "unknown" },
		"provider multi-hop":    func(f *routeProbeTargetFixture) { f.profile.Route.ProviderMultiHop = true },
		"uniqueness disabled":   func(f *routeProbeTargetFixture) { f.profile.UniqueIPRequired = false },
		"kill switch disabled":  func(f *routeProbeTargetFixture) { f.profile.KillSwitchRequired = false },
		"invalid profile ID":    func(f *routeProbeTargetFixture) { f.profile.ID = "invalid" },
		"wrong profile status":  func(f *routeProbeTargetFixture) { f.profile.Status = "active" },
		"assigned tunnel ID":    func(f *routeProbeTargetFixture) { f.profile.TunnelID = "assigned" },
		"legacy helper":         func(f *routeProbeTargetFixture) { f.helper.Interface = LabRouteInterface - 1 },
		"missing authorization": func(f *routeProbeTargetFixture) { f.helper.AuthorizationConfigured = false },
		"invalid helper key":    func(f *routeProbeTargetFixture) { f.helper.PublicKeySHA256 = "invalid" },
		"wrong lab topology":    func(f *routeProbeTargetFixture) { f.lab.Topology = "" },
		"wrong target topology": func(f *routeProbeTargetFixture) { f.target.Topology = "" },
		"sealed lab":            func(f *routeProbeTargetFixture) { f.lab.State = LabSealed },
		"missing generation":    func(f *routeProbeTargetFixture) { f.target.TunnelGeneration = "" },
		"invalid generation":    func(f *routeProbeTargetFixture) { f.target.TunnelGeneration = "invalid" },
		"legacy probe policy":   func(f *routeProbeTargetFixture) { f.target.Policy = LabMultiProbeOp },
		"invalid probe pin":     func(f *routeProbeTargetFixture) { f.target.IdentIPv4 = "10.0.0.1" },
		"stale helper epoch": func(f *routeProbeTargetFixture) {
			f.binding.HelperEpoch = "helper_ffffffffffffffffffffffffffffffff"
		},
		"foreign binding runtime": func(f *routeProbeTargetFixture) {
			f.binding.RuntimeID = "runtime_ffffffffffffffffffffffffffffffff"
		},
		"foreign lab profile": func(f *routeProbeTargetFixture) {
			f.lab.ProfileID = "profile_ffffffffffffffff"
		},
		"foreign target profile": func(f *routeProbeTargetFixture) {
			f.target.ProfileID = "profile_ffffffffffffffff"
		},
		"foreign target namespace": func(f *routeProbeTargetFixture) {
			f.target.Namespace = "egresslab-lab-ffffffffffffffff"
		},
		"foreign target key": func(f *routeProbeTargetFixture) {
			f.target.PublicKeySHA256 = strings.Repeat("f", 64)
		},
	} {
		t.Run(name, func(t *testing.T) {
			bad := fixture
			mutate(&bad)
			if err := bad.validate(); !errors.Is(err, ErrRouteProbeTargetInvalid) {
				t.Fatalf("expected invalid target error, got %v", err)
			}
		})
	}
}

func TestDoubleHopCannotUseLegacyProbeSigner(t *testing.T) {
	double := newRouteProbeTargetFixture()
	if err := double.validate(); err != nil {
		t.Fatal(err)
	}
	single := double
	single.profile.Route = RouteDefinition{}
	single.lab.Topology, single.target.Topology = "", ""
	now := time.Unix(1795500000, 0).UTC()

	for name, mint := range map[string]func(*seedSigner, routeProbeTargetFixture) (LabCapability, error){
		"single source": func(s *seedSigner, f routeProbeTargetFixture) (LabCapability, error) {
			return MintPermitProbe(s, f.profile, f.binding, f.helper, f.lab, now)
		},
		"multi-source V1": func(s *seedSigner, f routeProbeTargetFixture) (LabCapability, error) {
			policy := f.target.LabMultiProbePolicy
			policy.Policy = LabMultiProbeOp
			return MintPermitMultiProbe(s, f.profile, f.binding, f.helper, f.lab, policy, now)
		},
		"generation-bound V2": func(s *seedSigner, f routeProbeTargetFixture) (LabCapability, error) {
			return MintPermitMultiProbeV2(s, f.profile, f.binding, f.helper, f.lab, f.target, now)
		},
	} {
		t.Run(name, func(t *testing.T) {
			signer := newSeedSigner()
			if _, err := mint(signer, single); err != nil || signer.signs != 1 {
				t.Fatalf("valid single-hop control did not sign: %v", err)
			}
			if capability, err := mint(signer, double); err == nil || capability != (LabCapability{}) || signer.signs != 1 {
				t.Fatalf("expected double-hop refusal before signing, got %d signatures: %v", signer.signs, err)
			}
		})
	}
}
