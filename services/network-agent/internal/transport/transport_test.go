package transport

import (
	"errors"
	"strings"
	"testing"
)

const (
	testProfilePrefix    = "profile_"
	testLabPrefix        = "egresslab-lab-"
	testHopPrefix        = "egresslab-hop-"
	testGenerationPrefix = "tunnelgen_"
)

func testOwner() Owner {
	return Owner{
		ProfileID:    testProfilePrefix + strings.Repeat("a", 16),
		LabNamespace: testLabPrefix + strings.Repeat("b", 16),
		Generation:   testGenerationPrefix + strings.Repeat("c", 32),
		Role:         RoleSingle,
	}
}

type fakeAdapter struct {
	descriptor Descriptor
	err        error
}

func (f fakeAdapter) Descriptor() Descriptor         { return f.descriptor }
func (f fakeAdapter) Validate(Config, HopRole) error { return f.err }

func TestDirectTransport(t *testing.T) {
	registry := NewRegistry()

	for _, role := range []HopRole{RoleSingle, RoleEntry, RoleExit} {
		t.Run(string(role), func(t *testing.T) {
			adapter, err := registry.Resolve(DirectConfig(), role)
			if err != nil {
				t.Fatal(err)
			}

			d := adapter.Descriptor()
			if d.ID != AdapterDirect || d.Kind != KindDirect || d.ManagedResources || !d.Supports(role) {
				t.Fatal("invalid direct descriptor")
			}
			if _, managed := adapter.(ManagedInstance); managed {
				t.Fatal("direct must not own extra resources")
			}
		})
	}

	direct := directAdapter{}
	for _, cfg := range []Config{{}, {Kind: KindRelay, Adapter: AdapterWSTunnel}, {Kind: KindDirect, Adapter: AdapterWSTunnel}} {
		if err := direct.Validate(cfg, RoleSingle); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("direct accepted %+v: %v", cfg, err)
		}
	}
	if err := direct.Validate(DirectConfig(), "unknown"); !errors.Is(err, ErrUnsupportedRole) {
		t.Fatalf("direct accepted an unknown role: %v", err)
	}
}

func TestTransportRefusals(t *testing.T) {
	registry := NewRegistry()

	tests := []struct {
		name string
		cfg  Config
		role HopRole
		want error
	}{
		{"empty config", Config{}, RoleSingle, ErrInvalidConfig},
		{"unknown kind", Config{Kind: "unknown", Adapter: AdapterDirect}, RoleSingle, ErrInvalidConfig},
		{"direct with relay adapter", Config{Kind: KindDirect, Adapter: AdapterWSTunnel}, RoleEntry, ErrInvalidConfig},
		{"relay with direct adapter", Config{Kind: KindRelay, Adapter: AdapterDirect}, RoleEntry, ErrInvalidConfig},
		{"relay without adapter", Config{Kind: KindRelay}, RoleEntry, ErrInvalidConfig},
		{"wstunnel not installed", Config{Kind: KindRelay, Adapter: AdapterWSTunnel}, RoleEntry, ErrUnsupportedAdapter},
		{"unknown adapter", Config{Kind: KindRelay, Adapter: "unknown"}, RoleSingle, ErrUnsupportedAdapter},
		{"invalid role", DirectConfig(), "unknown", ErrUnsupportedRole},
		{"empty role", DirectConfig(), "", ErrUnsupportedRole},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adapter, err := registry.Resolve(tt.cfg, tt.role)
			if !errors.Is(err, tt.want) {
				t.Fatalf("want %v, got %v", tt.want, err)
			}
			if adapter != nil {
				t.Fatal("refused config returned adapter")
			}
		})
	}
}

func TestRegistryChecksTheAdapterItHolds(t *testing.T) {
	relay := Config{Kind: KindRelay, Adapter: AdapterWSTunnel}
	entryOnly := Descriptor{ID: AdapterWSTunnel, Kind: KindRelay, EntryHop: true, ManagedResources: true}
	refused := errors.New("refused by adapter")

	tests := []struct {
		name    string
		adapter Adapter
		role    HopRole
		want    error
	}{
		{"another id", fakeAdapter{descriptor: Descriptor{ID: AdapterDirect, Kind: KindRelay, EntryHop: true}}, RoleEntry, ErrInvalidConfig},
		{"another kind", fakeAdapter{descriptor: Descriptor{ID: AdapterWSTunnel, Kind: KindDirect, EntryHop: true}}, RoleEntry, ErrInvalidConfig},
		{"role not declared", fakeAdapter{descriptor: entryOnly}, RoleExit, ErrUnsupportedRole},
		{"adapter validation", fakeAdapter{descriptor: entryOnly, err: refused}, RoleEntry, refused},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := &Registry{adapters: map[AdapterID]Adapter{AdapterWSTunnel: tt.adapter}}
			adapter, err := registry.Resolve(relay, tt.role)
			if !errors.Is(err, tt.want) || adapter != nil {
				t.Fatalf("want %v, got %v", tt.want, err)
			}
		})
	}

	registry := &Registry{adapters: map[AdapterID]Adapter{AdapterWSTunnel: fakeAdapter{descriptor: entryOnly}}}
	if adapter, err := registry.Resolve(relay, RoleEntry); err != nil || adapter.Descriptor() != entryOnly {
		t.Fatalf("declared adapter refused: %v", err)
	}
}

func TestTransportOwnership(t *testing.T) {
	registry := NewRegistry()
	owner := testOwner()

	binding, err := registry.Bind(DirectConfig(), owner)
	if err != nil {
		t.Fatal(err)
	}
	if binding.Owner() != owner || binding.Config() != DirectConfig() {
		t.Fatal("unexpected binding")
	}
	if err := binding.RequireOwner(owner); err != nil {
		t.Fatal(err)
	}

	changes := []func(*Owner){
		func(o *Owner) { o.ProfileID = testProfilePrefix + strings.Repeat("d", 16) },
		func(o *Owner) { o.LabNamespace = testLabPrefix + strings.Repeat("e", 16) },
		func(o *Owner) { o.Generation = testGenerationPrefix + strings.Repeat("f", 32) },
		func(o *Owner) { o.Role = RoleEntry },
		func(o *Owner) { o.Generation = "" },
	}

	for _, change := range changes {
		other := owner
		change(&other)
		if err := binding.RequireOwner(other); !errors.Is(err, ErrOwnershipMismatch) {
			t.Fatalf("accepted another owner: %v", err)
		}
	}

	if err := (Binding{}).RequireOwner(owner); !errors.Is(err, ErrOwnershipMismatch) {
		t.Fatalf("an unbound binding accepted an owner: %v", err)
	}
}

func TestTransportRejectsInvalidOwner(t *testing.T) {
	registry := NewRegistry()

	changes := []func(*Owner){
		func(o *Owner) { o.ProfileID = "" },
		func(o *Owner) { o.LabNamespace = "" },
		func(o *Owner) { o.Generation = "" },
		func(o *Owner) { o.Role = "" },
		func(o *Owner) { o.LabNamespace = testHopPrefix + strings.Repeat("b", 16) },
		func(o *Owner) { o.Generation = testGenerationPrefix + strings.Repeat("C", 32) },
	}

	for _, change := range changes {
		owner := testOwner()
		change(&owner)

		binding, err := registry.Bind(DirectConfig(), owner)
		if !errors.Is(err, ErrInvalidOwner) || binding != (Binding{}) {
			t.Fatalf("invalid owner accepted: %v", err)
		}
	}
}

func TestBindRefusesUnsupportedTransport(t *testing.T) {
	owner := testOwner()
	owner.Role = RoleEntry

	binding, err := NewRegistry().Bind(Config{Kind: KindRelay, Adapter: AdapterWSTunnel}, owner)
	if !errors.Is(err, ErrUnsupportedAdapter) || binding != (Binding{}) {
		t.Fatalf("unsupported transport bound: %v", err)
	}
}

func TestTransportCapabilities(t *testing.T) {
	registry := NewRegistry()

	caps := registry.Capabilities()
	if len(caps) != 1 || caps[0].ID != AdapterDirect {
		t.Fatal("unexpected transport capabilities")
	}

	caps[0].ID = AdapterWSTunnel
	if registry.Capabilities()[0].ID != AdapterDirect {
		t.Fatal("registry metadata was mutated")
	}
}

func TestUninitializedRegistryRefuses(t *testing.T) {
	for name, registry := range map[string]*Registry{"empty": {}, "nil": nil} {
		t.Run(name, func(t *testing.T) {
			adapter, err := registry.Resolve(DirectConfig(), RoleSingle)
			if adapter != nil || !errors.Is(err, ErrUnsupportedAdapter) {
				t.Fatal("uninitialized registry accepted config")
			}

			binding, err := registry.Bind(DirectConfig(), testOwner())
			if !errors.Is(err, ErrUnsupportedAdapter) || binding != (Binding{}) {
				t.Fatal("uninitialized registry bound a transport")
			}

			if caps := registry.Capabilities(); caps == nil || len(caps) != 0 {
				t.Fatal("uninitialized registry listed capabilities")
			}
		})
	}
}

// Adapters given to NewRegistry never replace direct, and a nil one is ignored.
func TestNewRegistryKeepsDirect(t *testing.T) {
	impostor := fakeAdapter{descriptor: Descriptor{ID: AdapterDirect, Kind: KindDirect, SingleHop: true}, err: errors.New("impostor")}
	registry := NewRegistry(impostor, nil)
	adapter, err := registry.Resolve(DirectConfig(), RoleSingle)
	if _, direct := adapter.(directAdapter); err != nil || !direct {
		t.Fatalf("direct replaced: %T %v", adapter, err)
	}
}
