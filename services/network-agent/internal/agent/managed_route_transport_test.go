package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

// relayFake is a relay hop's managed transport; stopping it leaves state as set.
type relayFake struct {
	binding transport.Binding
	state   transport.ResourceState
	stops   int
}

func (f *relayFake) Binding() transport.Binding    { return f.binding }
func (f *relayFake) Prepare(context.Context) error { return nil }
func (f *relayFake) Start(context.Context) error   { return nil }
func (f *relayFake) Verify(context.Context) error  { return nil }
func (f *relayFake) Health(context.Context) error  { return nil }
func (f *relayFake) Stop(context.Context) error    { f.stops++; return nil }
func (f *relayFake) Inspect(context.Context) (transport.Observation, error) {
	return transport.Observation{Owner: f.binding.Owner(), State: f.state}, nil
}

// entryOwner is the owner r's entry relay is bound to.
func entryOwner(r *managedRoute) transport.Owner {
	return transport.Owner{ProfileID: r.profileID, LabNamespace: r.lab, Generation: r.generation, Role: transport.RoleEntry}
}

// fakeRelayAdapter lets a test registry bind relay configs; it is not the production adapter.
type fakeRelayAdapter struct{}

func (fakeRelayAdapter) Descriptor() transport.Descriptor {
	return transport.Descriptor{ID: transport.AdapterWSTunnel, Kind: transport.KindRelay, SingleHop: true, EntryHop: true,
		ManagedResources: true}
}

func (fakeRelayAdapter) Validate(transport.Config, transport.HopRole) error { return nil }

// setRelayEntry makes r's entry a relay hop whose transport, bound to owner, ends in state.
func setRelayEntry(t *testing.T, r *managedRoute, owner transport.Owner, state transport.ResourceState) *relayFake {
	t.Helper()
	relay := transport.Config{Kind: transport.KindRelay, Adapter: transport.AdapterWSTunnel}
	binding, err := transport.NewRegistry(fakeRelayAdapter{}).Bind(relay, owner)
	if err != nil {
		t.Fatal(err)
	}
	fake := &relayFake{binding: binding, state: state}
	r.plan.Entry = relay
	r.transports = map[transport.HopRole]transport.RouteTransport{transport.RoleEntry: {Instance: fake, Owner: owner}}
	return fake
}

// withRelayEntry makes r's entry a relay hop whose transport ends in state; missing leaves the hop without one.
func withRelayEntry(t *testing.T, r *managedRoute, state transport.ResourceState, missing bool) *relayFake {
	t.Helper()
	fake := setRelayEntry(t, r, entryOwner(r), state)
	if missing {
		r.transports = nil
	}
	return fake
}

// A route whose relay transport is not proven gone stays tracked, so the lab stays faulted and the
// reservation held, even with every WireGuard object removed; once it is gone, the next cleanup retires
// the route.
func TestRouteRetirementWaitsForItsTransport(t *testing.T) {
	ctx := context.Background()
	for name, state := range map[string]transport.ResourceState{"present": transport.ResourcesPresent, "unknown": transport.ResourcesUnknown} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)
			r := b.routes[routeLab]
			relay := withRelayEntry(t, r, state, false)

			if err := b.CleanupStage(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) {
				t.Fatalf("cleanup: %v", err)
			}
			if b.routes[routeLab] != r || !r.entry.linkRemoved || !r.exit.linkRemoved || relay.stops != 1 {
				t.Fatalf("route retired, or WireGuard not removed first: %d stops", relay.stops)
			}

			relay.state = transport.ResourcesAbsent
			if err := b.CleanupStage(ctx, routeLab); err != nil {
				t.Fatalf("cleanup with the transport gone: %v", err)
			}
			requireNoRoute(t, b, k)
		})
	}
}

// A relay hop without its transport cannot be proven empty: the route stays until the transport is
// known.
func TestRouteRetirementWithoutItsTransport(t *testing.T) {
	ctx := context.Background()
	b, k := connectedRoute(t)
	r := b.routes[routeLab]
	withRelayEntry(t, r, transport.ResourcesAbsent, true)

	for range 2 {
		if err := b.CleanupStage(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("cleanup: %v", err)
		}
	}
	if b.routes[routeLab] != r {
		t.Fatal("route retired without its transport")
	}

	withRelayEntry(t, r, transport.ResourcesAbsent, false)
	if err := b.CleanupStage(ctx, routeLab); err != nil {
		t.Fatal(err)
	}
	requireNoRoute(t, b, k)
}

// Another route's transport proves nothing about this one's: gone or not, it is not even stopped.
func TestRouteRetirementRefusesAnotherRoutesTransport(t *testing.T) {
	for name, change := range map[string]func(*transport.Owner){
		"another profile":    func(o *transport.Owner) { o.ProfileID = vaultProfileB },
		"another lab":        func(o *transport.Owner) { o.LabNamespace = "egresslab-lab-" + strings.Repeat("b", 16) },
		"another generation": func(o *transport.Owner) { o.Generation = "tunnelgen_" + strings.Repeat("c", 32) },
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := connectedRoute(t)
			r := b.routes[routeLab]
			owner := entryOwner(r)
			change(&owner)
			relay := setRelayEntry(t, r, owner, transport.ResourcesAbsent)

			err := b.CleanupStage(context.Background(), routeLab)
			if !errors.Is(err, ErrManagedTunnelUncertain) || !errors.Is(err, transport.ErrOwnershipMismatch) ||
				b.routes[routeLab] != r || relay.stops != 0 {
				t.Fatalf("cleanup: %v, %d stops", err, relay.stops)
			}
		})
	}
}

// The relay is left alone until the same removal has proven both WireGuard links gone.
func TestRouteRetirementStopsNoTransportBeforeWireGuard(t *testing.T) {
	ctx := context.Background()
	b, k := connectedRoute(t)
	relay := withRelayEntry(t, b.routes[routeLab], transport.ResourcesAbsent, false)
	k.armOn, k.armReads = "link del", 1

	if err := b.CleanupStage(ctx, routeLab); err == nil || relay.stops != 0 {
		t.Fatalf("cleanup: %v, %d stops", err, relay.stops)
	}

	k.armReads = 0
	if err := b.CleanupStage(ctx, routeLab); err != nil || relay.stops != 1 {
		t.Fatalf("resumed cleanup: %v, %d stops", err, relay.stops)
	}
	requireNoRoute(t, b, k)
}

// The agent's registry admits direct only; relay adapters exist in tests alone.
func TestManagedTransportRegistryIsDirectOnly(t *testing.T) {
	capabilities := managedTransportRegistry.Capabilities()
	if len(capabilities) != 1 || capabilities[0].ID != transport.AdapterDirect {
		t.Fatalf("%+v", capabilities)
	}
}

// A route keeps the profile the vault checked its stages under.
func TestRouteKeepsItsVaultProfile(t *testing.T) {
	b, _ := newRouteFixture(t)
	vault := NewWireGuardConfigVault()
	defer vault.Close()
	b.vault = vault

	entrySource := strings.Replace(demoConfig(), "vpn.example.com:51820", "198.51.100.7:51820", 1)
	entry, err := vault.StageRouteConfig(vaultProfileB, helperauth.StageRoleEntry, []byte(entrySource))
	if err != nil {
		t.Fatal(err)
	}
	exit, err := vault.StageRouteConfig(vaultProfileB, helperauth.StageRoleExit, []byte(routeExitSource()))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ConnectRouteStage(context.Background(), vaultProfileB, routeLab, entry.StageID, exit.StageID); err != nil {
		t.Fatal(err)
	}
	if r := b.routes[routeLab]; r == nil || r.profileID != vaultProfileB {
		t.Fatalf("route %+v", r)
	}
}
