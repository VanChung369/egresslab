package wstunnel

import (
	"errors"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

var relayConfig = transport.Config{Kind: transport.KindRelay, Adapter: transport.AdapterWSTunnel}

func TestAdapterCapabilities(t *testing.T) {
	d := Adapter{}.Descriptor()

	if d.ID != transport.AdapterWSTunnel || d.Kind != transport.KindRelay || !d.ManagedResources {
		t.Fatal("invalid adapter descriptor")
	}
	if !d.Supports(transport.RoleSingle) || !d.Supports(transport.RoleEntry) || d.Supports(transport.RoleExit) {
		t.Fatal("invalid hop capabilities")
	}
}

func TestAdapterValidation(t *testing.T) {
	a := Adapter{}

	for _, role := range []transport.HopRole{transport.RoleSingle, transport.RoleEntry} {
		if err := a.Validate(relayConfig, role); err != nil {
			t.Fatal(err)
		}
	}

	for _, role := range []transport.HopRole{transport.RoleExit, "unknown", ""} {
		if err := a.Validate(relayConfig, role); !errors.Is(err, transport.ErrUnsupportedRole) {
			t.Fatalf("expected role refusal for %q: %v", role, err)
		}
	}

	for _, invalid := range []transport.Config{
		{},
		transport.DirectConfig(),
		{Kind: transport.KindRelay, Adapter: "unknown"},
		{Kind: transport.KindDirect, Adapter: transport.AdapterWSTunnel},
		{Kind: transport.KindRelay},
	} {
		if err := a.Validate(invalid, transport.RoleSingle); !errors.Is(err, transport.ErrInvalidConfig) {
			t.Fatalf("expected config refusal for %+v: %v", invalid, err)
		}
	}
}

func TestAdapterIsNotAManagedInstanceYet(t *testing.T) {
	var adapter transport.Adapter = Adapter{}
	if _, managed := adapter.(transport.ManagedInstance); managed {
		t.Fatal("the adapter has a lifecycle before K.D")
	}
}

func TestCandidateIsNotEnabled(t *testing.T) {
	registry := transport.NewRegistry()

	for _, role := range []transport.HopRole{transport.RoleSingle, transport.RoleEntry} {
		adapter, err := registry.Resolve(relayConfig, role)
		if adapter != nil || !errors.Is(err, transport.ErrUnsupportedAdapter) {
			t.Fatalf("unverified candidate is enabled for %q", role)
		}
	}

	for _, d := range registry.Capabilities() {
		if d.ID == transport.AdapterWSTunnel {
			t.Fatal("unverified candidate is advertised")
		}
	}
}
