package control

import (
	"errors"
	"testing"
	"time"
)

var testRelayHop = HopTransport{Kind: TransportKindRelay, Adapter: TransportAdapterWSTunnel}

func TestLegacyTransportPlan(t *testing.T) {
	tests := []struct {
		name  string
		route RouteDefinition
		want  TransportPlan
	}{
		{"legacy profile", RouteDefinition{}, TransportPlan{Topology: TopologySingleHop, Entry: directHopTransport()}},
		{"explicit single direct", RouteDefinition{Topology: TopologySingleHop, Transport: TransportDirect},
			TransportPlan{Topology: TopologySingleHop, Entry: directHopTransport()}},
		{"double direct", RouteDefinition{Topology: TopologyDoubleHop, Transport: TransportDirect},
			TransportPlan{Topology: TopologyDoubleHop, Entry: directHopTransport(), Exit: directHopTransport()}},
		{"provider multi-hop", RouteDefinition{Topology: TopologySingleHop, Transport: TransportDirect, ProviderMultiHop: true},
			TransportPlan{Topology: TopologySingleHop, Entry: directHopTransport(), ProviderMultiHop: true}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.route.TransportPlan()
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("want %+v, got %+v", tt.want, got)
			}
			if err := got.RequireDirect(); err != nil {
				t.Fatalf("direct plan refused: %v", err)
			}
		})
	}
}

func TestTransportPlanRefusesManagedRoute(t *testing.T) {
	for _, plan := range []TransportPlan{
		{Topology: TopologySingleHop, Entry: testRelayHop},
		{Topology: TopologyDoubleHop, Entry: testRelayHop, Exit: directHopTransport()},
	} {
		if err := plan.Validate(); err != nil {
			t.Fatal(err)
		}
		if err := plan.RequireDirect(); !errors.Is(err, ErrTransportNotEnabled) {
			t.Fatalf("managed route was admitted: %v", err)
		}
	}
}

func TestInvalidTransportPlans(t *testing.T) {
	direct := directHopTransport()

	for name, plan := range map[string]TransportPlan{
		"empty":                       {},
		"single with exit":            {Topology: TopologySingleHop, Entry: direct, Exit: direct},
		"double without exit":         {Topology: TopologyDoubleHop, Entry: direct},
		"exit relay":                  {Topology: TopologyDoubleHop, Entry: direct, Exit: testRelayHop},
		"double provider multi-hop":   {Topology: TopologyDoubleHop, Entry: direct, Exit: direct, ProviderMultiHop: true},
		"relay with provider":         {Topology: TopologySingleHop, Entry: testRelayHop, ProviderMultiHop: true},
		"unknown topology":            {Topology: "triple_hop", Entry: direct},
		"unknown kind":                {Topology: TopologySingleHop, Entry: HopTransport{Kind: "tunnel", Adapter: TransportAdapterDirect}},
		"direct kind, relay adapter":  {Topology: TopologySingleHop, Entry: HopTransport{Kind: TransportKindDirect, Adapter: TransportAdapterWSTunnel}},
		"relay kind, direct adapter":  {Topology: TopologySingleHop, Entry: HopTransport{Kind: TransportKindRelay, Adapter: TransportAdapterDirect}},
		"relay with another adapter":  {Topology: TopologySingleHop, Entry: HopTransport{Kind: TransportKindRelay, Adapter: "other"}},
		"exit with an unknown kind":   {Topology: TopologyDoubleHop, Entry: direct, Exit: HopTransport{Kind: "tunnel", Adapter: TransportAdapterDirect}},
		"double relay entry provider": {Topology: TopologyDoubleHop, Entry: testRelayHop, Exit: direct, ProviderMultiHop: true},
	} {
		t.Run(name, func(t *testing.T) {
			if err := plan.Validate(); !errors.Is(err, ErrValidation) {
				t.Fatalf("invalid plan accepted: %v", err)
			}
			if err := plan.RequireDirect(); !errors.Is(err, ErrValidation) {
				t.Fatalf("invalid plan reached the direct check: %v", err)
			}
		})
	}
}

func TestUnsupportedStoredTransport(t *testing.T) {
	for _, topology := range []string{TopologySingleHop, TopologyDoubleHop} {
		route := RouteDefinition{Topology: topology, Transport: TransportAdapterWSTunnel}

		plan, err := route.TransportPlan()
		if !errors.Is(err, ErrValidation) || plan != (TransportPlan{}) {
			t.Fatalf("%s: unsupported route accepted: %+v, %v", topology, plan, err)
		}

		profile := RoutingProfile{Route: route}
		if profile.SingleHop() || profile.DirectDoubleHop() || profile.MatchesLabTopology("") ||
			profile.MatchesLabTopology(TopologyDoubleHop) {
			t.Fatalf("%s: unsupported route treated as direct", topology)
		}
	}
}

func TestDirectSignersRefuseOtherTransports(t *testing.T) {
	now := time.Unix(1795500000, 0)
	config := []byte("[Interface]\n")

	mint := func(route RouteDefinition) (*seedSigner, map[string]func() error) {
		signer, profile, info, binding, lab, policy := multiProbeFixture()
		profile.Route = route
		info.Interface = LabRouteTrafficInterface + 1
		if profile.Route.Topology == TopologyDoubleHop {
			lab.Topology = TopologyDoubleHop
		}

		stage := LabStageInfo{ProfileID: profile.ID, StageID: "wgstage_0123456789abcdef0123456789abcdef", Compatible: true}
		entry, exit := stage, stage
		entry.Role = RouteStageRoleEntry
		exit.Role, exit.StageID = RouteStageRoleExit, "wgstage_ffffffffffffffffffffffffffffffff"

		target := LabMultiProbeTarget{ProfileID: profile.ID, Namespace: binding.Namespace,
			TunnelGeneration: testLabGenerationA, Topology: lab.Topology, LabMultiProbePolicy: policy}
		target.Policy = LabMultiProbeV2Op
		routeTarget := target
		routeTarget.Policy = LabRouteProbeOp

		calls := map[string]func() error{
			"CreateLab":      func() error { _, err := MintCreateLab(signer, profile, info, now); return err },
			"StageConfig":    func() error { _, err := MintStageConfig(signer, profile, config, info, now); return err },
			"ConnectTunnel":  func() error { _, err := MintConnectTunnel(signer, profile, binding, info, stage, now); return err },
			"CreateRouteLab": func() error { _, err := MintCreateRouteLab(signer, profile, info, now); return err },
			"RouteStageConfig": func() error {
				_, err := MintRouteStageConfig(signer, profile, RouteStageRoleEntry, config, info, now)
				return err
			},
			"ConnectRoute": func() error { _, err := MintConnectRoute(signer, profile, binding, info, entry, exit, now); return err },
			"PermitProbe":  func() error { _, err := MintPermitProbe(signer, profile, binding, info, lab, now); return err },
			"PermitMultiProbe": func() error {
				_, err := MintPermitMultiProbe(signer, profile, binding, info, lab, policy, now)
				return err
			},
			"PermitMultiProbeV2": func() error {
				_, err := MintPermitMultiProbeV2(signer, profile, binding, info, lab, target, now)
				return err
			},
			"PermitRouteProbe": func() error {
				_, err := mintPermitRouteProbe(signer, profile, binding, info, lab, routeTarget, now)
				return err
			},
		}

		return signer, calls
	}

	singleHop := []string{"CreateLab", "StageConfig", "ConnectTunnel", "PermitProbe", "PermitMultiProbe", "PermitMultiProbeV2"}
	doubleHop := []string{"CreateRouteLab", "RouteStageConfig", "ConnectRoute", "PermitRouteProbe"}

	for topology, signers := range map[string][]string{TopologySingleHop: singleHop, TopologyDoubleHop: doubleHop} {
		_, direct := mint(RouteDefinition{Topology: topology, Transport: TransportDirect})
		for _, name := range signers {
			if err := direct[name](); err != nil {
				t.Errorf("%s %s: direct route refused: %v", topology, name, err)
			}
		}

		signer, relay := mint(RouteDefinition{Topology: topology, Transport: TransportAdapterWSTunnel})
		for name, call := range relay {
			before := signer.signs
			if err := call(); err == nil || signer.signs != before {
				t.Errorf("%s %s: a route that is not direct reached the signer: %v", topology, name, err)
			}
		}
	}
}
