package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

var testRelayTransport = transport.Config{Kind: transport.KindRelay, Adapter: transport.AdapterWSTunnel}

func TestSingleHopRefusesUnsupportedTransport(t *testing.T) {
	var backend ManagedTunnelBackend

	for name, tc := range map[string]struct {
		plan transport.RoutePlan
		want error
	}{
		"relay":           {transport.RoutePlan{Topology: transport.TopologySingleHop, Entry: testRelayTransport}, transport.ErrUnsupportedAdapter},
		"double topology": {transport.DirectDoubleHopPlan(), transport.ErrInvalidRoutePlan},
		"empty plan":      {transport.RoutePlan{}, transport.ErrInvalidRoutePlan},
	} {
		t.Run(name, func(t *testing.T) {
			err := backend.connectStageWithPlan(context.Background(), "", "", "", tc.plan)
			if !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

func TestDoubleHopRefusesUnsupportedTransport(t *testing.T) {
	var backend ManagedTunnelBackend

	for name, tc := range map[string]struct {
		plan transport.RoutePlan
		want error
	}{
		"entry relay":     {transport.RoutePlan{Topology: transport.TopologyDoubleHop, Entry: testRelayTransport, Exit: transport.DirectConfig()}, transport.ErrUnsupportedAdapter},
		"exit relay":      {transport.RoutePlan{Topology: transport.TopologyDoubleHop, Entry: transport.DirectConfig(), Exit: testRelayTransport}, transport.ErrUnsupportedAdapter},
		"both relays":     {transport.RoutePlan{Topology: transport.TopologyDoubleHop, Entry: testRelayTransport, Exit: testRelayTransport}, transport.ErrUnsupportedAdapter},
		"single topology": {transport.DirectSingleHopPlan(), transport.ErrInvalidRoutePlan},
		"empty plan":      {transport.RoutePlan{}, transport.ErrInvalidRoutePlan},
	} {
		t.Run(name, func(t *testing.T) {
			err := backend.connectRouteStageWithPlan(context.Background(), "", "", "", "", tc.plan)
			if !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

func TestDirectPlansReachExistingValidation(t *testing.T) {
	var backend ManagedTunnelBackend

	for name, connect := range map[string]func() error{
		"single": func() error { return backend.ConnectStage(context.Background(), "", "not a lab", "") },
		"double": func() error { return backend.ConnectRouteStage(context.Background(), "", "not a lab", "", "") },
	} {
		err := connect()
		if err == nil || errors.Is(err, transport.ErrUnsupportedAdapter) || errors.Is(err, transport.ErrInvalidRoutePlan) ||
			err.Error() != "invalid lab namespace" {
			t.Errorf("%s: direct plan did not reach the namespace check: %v", name, err)
		}
	}
}
