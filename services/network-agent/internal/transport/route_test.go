package transport

import (
	"errors"
	"testing"
)

var testRelay = Config{Kind: KindRelay, Adapter: AdapterWSTunnel}

func TestRoutePlanValidation(t *testing.T) {
	registry := NewRegistry()

	tests := []struct {
		name string
		plan RoutePlan
		want error
	}{
		{"single direct", DirectSingleHopPlan(), nil},
		{"double direct", DirectDoubleHopPlan(), nil},
		{"empty plan", RoutePlan{}, ErrInvalidRoutePlan},
		{"unknown topology", RoutePlan{Topology: "triple_hop", Entry: DirectConfig()}, ErrInvalidRoutePlan},
		{"single with exit", RoutePlan{Topology: TopologySingleHop, Entry: DirectConfig(), Exit: DirectConfig()}, ErrInvalidRoutePlan},
		{"missing entry", RoutePlan{Topology: TopologySingleHop}, ErrInvalidConfig},
		{"double missing entry", RoutePlan{Topology: TopologyDoubleHop, Exit: DirectConfig()}, ErrInvalidConfig},
		{"missing exit", RoutePlan{Topology: TopologyDoubleHop, Entry: DirectConfig()}, ErrInvalidConfig},
		{"single relay", RoutePlan{Topology: TopologySingleHop, Entry: testRelay}, ErrUnsupportedAdapter},
		{"double entry relay", RoutePlan{Topology: TopologyDoubleHop, Entry: testRelay, Exit: DirectConfig()}, ErrUnsupportedAdapter},
		{"double exit relay", RoutePlan{Topology: TopologyDoubleHop, Entry: DirectConfig(), Exit: testRelay}, ErrUnsupportedAdapter},
		{"double relay", RoutePlan{Topology: TopologyDoubleHop, Entry: testRelay, Exit: testRelay}, ErrUnsupportedAdapter},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.plan.Validate(registry); !errors.Is(err, tt.want) {
				t.Fatalf("want %v, got %v", tt.want, err)
			}
		})
	}
}

func TestRequireDirect(t *testing.T) {
	registry := NewRegistry()

	tests := []struct {
		name     string
		plan     RoutePlan
		expected Topology
		want     error
	}{
		{"single direct", DirectSingleHopPlan(), TopologySingleHop, nil},
		{"double direct", DirectDoubleHopPlan(), TopologyDoubleHop, nil},
		{"single as double", DirectSingleHopPlan(), TopologyDoubleHop, ErrInvalidRoutePlan},
		{"double as single", DirectDoubleHopPlan(), TopologySingleHop, ErrInvalidRoutePlan},
		{"empty plan", RoutePlan{}, TopologySingleHop, ErrInvalidRoutePlan},
		{"single relay", RoutePlan{Topology: TopologySingleHop, Entry: testRelay}, TopologySingleHop, ErrUnsupportedAdapter},
		{"double exit relay", RoutePlan{Topology: TopologyDoubleHop, Entry: DirectConfig(), Exit: testRelay}, TopologyDoubleHop, ErrUnsupportedAdapter},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.plan.RequireDirect(registry, tt.expected); !errors.Is(err, tt.want) {
				t.Fatalf("want %v, got %v", tt.want, err)
			}
		})
	}
}

func TestDirectBackendRefusesRegisteredRelay(t *testing.T) {
	registry := NewRegistry()
	registry.adapters[AdapterWSTunnel] = fakeAdapter{descriptor: Descriptor{
		ID: AdapterWSTunnel, Kind: KindRelay, SingleHop: true, EntryHop: true, ManagedResources: true,
	}}

	for name, tc := range map[string]struct {
		plan     RoutePlan
		expected Topology
	}{
		"single": {RoutePlan{Topology: TopologySingleHop, Entry: testRelay}, TopologySingleHop},
		"entry":  {RoutePlan{Topology: TopologyDoubleHop, Entry: testRelay, Exit: DirectConfig()}, TopologyDoubleHop},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.plan.Validate(registry); err != nil {
				t.Fatal(err)
			}
			if err := tc.plan.RequireDirect(registry, tc.expected); !errors.Is(err, ErrUnsupportedAdapter) {
				t.Fatalf("relay accepted by the direct backend: %v", err)
			}
		})
	}

	exit := RoutePlan{Topology: TopologyDoubleHop, Entry: DirectConfig(), Exit: testRelay}
	if err := exit.Validate(registry); !errors.Is(err, ErrUnsupportedRole) {
		t.Fatalf("relay accepted on an exit hop it does not declare: %v", err)
	}
	if err := exit.RequireDirect(registry, TopologyDoubleHop); !errors.Is(err, ErrUnsupportedRole) {
		t.Fatalf("relay exit accepted: %v", err)
	}
}

func TestRoutePlanWithoutRegistry(t *testing.T) {
	if err := DirectSingleHopPlan().RequireDirect(nil, TopologySingleHop); !errors.Is(err, ErrUnsupportedAdapter) {
		t.Fatalf("nil registry admitted a plan: %v", err)
	}
}

func TestDirectBackendRefusesRegisteredExitRelay(t *testing.T) {
	registry := NewRegistry()
	registry.adapters[AdapterWSTunnel] = fakeAdapter{descriptor: Descriptor{
		ID: AdapterWSTunnel, Kind: KindRelay, ExitHop: true, ManagedResources: true,
	}}

	plan := RoutePlan{Topology: TopologyDoubleHop, Entry: DirectConfig(), Exit: testRelay}
	if err := plan.Validate(registry); err != nil {
		t.Fatal(err)
	}
	if err := plan.RequireDirect(registry, TopologyDoubleHop); !errors.Is(err, ErrUnsupportedAdapter) {
		t.Fatalf("exit relay accepted by the direct backend: %v", err)
	}
}
