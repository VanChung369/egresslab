package transport

import (
	"errors"
	"testing"
)

func testExitRelayRegistry() *Registry {
	registry := NewRegistry()
	registry.adapters[AdapterWSTunnel] = fakeAdapter{descriptor: Descriptor{
		ID: AdapterWSTunnel, Kind: KindRelay, SingleHop: true, EntryHop: true, ExitHop: true, ManagedResources: true,
	}}
	return registry
}

func TestRouteResourceDemand(t *testing.T) {
	tests := []struct {
		name     string
		registry *Registry
		plan     RoutePlan
		want     ResourceDemand
	}{
		{"single direct", NewRegistry(), DirectSingleHopPlan(), ResourceDemand{WireGuardSlots: 1}},
		{"double direct", NewRegistry(), DirectDoubleHopPlan(), ResourceDemand{WireGuardSlots: 2}},
		{"single relay", testManagedRegistry(), RoutePlan{Topology: TopologySingleHop, Entry: testRelay},
			ResourceDemand{WireGuardSlots: 1, RelayHops: 1}},
		{"double entry relay", testManagedRegistry(),
			RoutePlan{Topology: TopologyDoubleHop, Entry: testRelay, Exit: DirectConfig()},
			ResourceDemand{WireGuardSlots: 2, RelayHops: 1}},
		{"model: double exit relay", testExitRelayRegistry(),
			RoutePlan{Topology: TopologyDoubleHop, Entry: DirectConfig(), Exit: testRelay},
			ResourceDemand{WireGuardSlots: 2, RelayHops: 1}},
		{"model: double relay", testExitRelayRegistry(),
			RoutePlan{Topology: TopologyDoubleHop, Entry: testRelay, Exit: testRelay},
			ResourceDemand{WireGuardSlots: 2, RelayHops: 2}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.plan.ResourceDemand(tt.registry)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("want %+v, got %+v", tt.want, got)
			}
		})
	}
}

func TestResourceDemandRefusals(t *testing.T) {
	tests := []struct {
		name     string
		registry *Registry
		plan     RoutePlan
		want     error
	}{
		{"unregistered relay", NewRegistry(), RoutePlan{Topology: TopologySingleHop, Entry: testRelay}, ErrUnsupportedAdapter},
		{"exit relay without exit role", testManagedRegistry(),
			RoutePlan{Topology: TopologyDoubleHop, Entry: DirectConfig(), Exit: testRelay}, ErrUnsupportedRole},
		{"empty plan", NewRegistry(), RoutePlan{}, ErrInvalidRoutePlan},
		{"no registry", nil, DirectSingleHopPlan(), ErrUnsupportedAdapter},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			demand, err := tt.plan.ResourceDemand(tt.registry)
			if !errors.Is(err, tt.want) || demand != (ResourceDemand{}) {
				t.Fatalf("want %v and no demand, got %v and %+v", tt.want, err, demand)
			}
		})
	}
}
