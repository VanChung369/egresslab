package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

const underlayRouteVia = `[{"dst":"198.51.100.7","gateway":"192.0.2.1","dev":"%s","prefsrc":"192.0.2.2",` +
	`"flags":[]%s,"mark":43981,"uid":0,"cache":[]}]`

// The test config names an MTU; without that line, the tunnel's comes from the underlay.
var withoutMTU = [2]string{"MTU = 1280\n", ""}

func TestManagedTunnelMTUFromUnderlay(t *testing.T) {
	for _, tt := range []struct {
		name    string
		devices map[string]int
		dev     string
		extra   string
		want    int
	}{
		{"ethernet", map[string]int{"eth0": 1500}, "eth0", "", 1420},
		{"WSL NAT at 1360", map[string]int{"eth0": 1360}, "eth0", "", 1280},
		{"jumbo frames", map[string]int{"eth0": 9000}, "eth0", "", 1420},
		{"another device", map[string]int{"eth0": 1500, "eth1": 1400}, "eth1", "", 1320},
		{"the route's own MTU", map[string]int{"eth0": 1500}, "eth0", `,"metrics":[{"mtu":1400}]`, 1320},
		{"a route MTU above its device's", map[string]int{"eth0": 1360}, "eth0", `,"metrics":[{"mtu":9000}]`, 1280},
		{"a learnt path MTU", map[string]int{"eth0": 1500}, "eth0", `,"expires":590,"metrics":[{"mtu":1300,"advmss":1260}]`, 1220},
		{"another metric only", map[string]int{"eth0": 1360}, "eth0", `,"metrics":[{"advmss":1300}]`, 1280},
		{"the smallest underlay", map[string]int{"eth0": 656}, "eth0", "", 576},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, kernel := newManagedTunnelFixture(t)
			kernel.underlayDevices = tt.devices
			kernel.underlayRoute = fmt.Sprintf(underlayRouteVia, tt.dev, tt.extra)
			ctx := context.Background()

			if err := b.connectConfig(ctx, vpnTestNS, vpnTestConfig(t, withoutMTU)); err != nil {
				t.Fatal(err)
			}

			tunnel := b.tunnels[vpnTestNS]
			if tunnel.network.mtu != tt.want || kernel.mtu != fmt.Sprint(tt.want) {
				t.Fatalf("MTU planned %d, set %s, want %d", tunnel.network.mtu, kernel.mtu, tt.want)
			}

			// Routed as WireGuard's own socket: to the pinned endpoint and port, with its mark, as UID 0.
			want := fmt.Sprintf("198.51.100.7 mark 0x%x ipproto udp dport 51820 uid 0", tunnel.mark)
			if len(kernel.underlayLookups) != 1 || kernel.underlayLookups[0] != want {
				t.Fatalf("lookups %q, want one %q", kernel.underlayLookups, want)
			}

			if err := b.VerifyConfigured(ctx, vpnTestNS); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A hostname is looked up with the address resolved and pinned for the tunnel.
func TestManagedTunnelMTUAfterResolution(t *testing.T) {
	b, kernel := newManagedTunnelFixture(t)
	b.lookupEndpoint = fixedLookup("8.8.8.8")
	b.vpn.rootNFT.list = func(context.Context, string) ([]byte, error) {
		return underlayListing(t, "8.8.8.8:51820", 0xabcd, "accept"), nil
	}
	kernel.wgOverrides["endpoints"] = demoKey(2) + "\t8.8.8.8:51820"

	cfg := mustParse(t, strings.Replace(demoConfig(), "MTU = 1280\n", "", 1))
	if err := b.connectConfig(context.Background(), vpnTestNS, cfg); err != nil {
		t.Fatal(err)
	}

	if len(kernel.underlayLookups) != 1 || !strings.HasPrefix(kernel.underlayLookups[0], "8.8.8.8 mark ") {
		t.Fatalf("lookups %q", kernel.underlayLookups)
	}
}

// A config's own MTU is kept, whatever the underlay.
func TestManagedTunnelConfigMTUSkipsUnderlay(t *testing.T) {
	b, kernel := newManagedTunnelFixture(t)
	kernel.underlayDevices = map[string]int{"eth0": 1360}

	if err := b.connectConfig(context.Background(), vpnTestNS, vpnTestConfig(t, [2]string{"MTU = 1280\n", "MTU = 1400\n"})); err != nil {
		t.Fatal(err)
	}

	if len(kernel.underlayLookups) != 0 || b.tunnels[vpnTestNS].network.mtu != 1400 {
		t.Fatalf("lookups %q, MTU %d", kernel.underlayLookups, b.tunnels[vpnTestNS].network.mtu)
	}
}

// Every refusal comes before any kernel change, and reserves nothing.
func TestManagedTunnelMTURefusals(t *testing.T) {
	for _, tt := range []struct {
		name    string
		fail    bool
		route   string
		devices map[string]int
		linkAs  string
	}{
		{name: "lookup fails", fail: true},
		{name: "no route", route: `[]`},
		{name: "null", route: `null`},
		{name: "two routes", route: `[{"dev":"eth0"},{"dev":"eth1"}]`},
		{name: "no device", route: fmt.Sprintf(underlayRouteVia, "", "")},
		{name: "unknown device", route: fmt.Sprintf(underlayRouteVia, "eth1", "")},
		{name: "another device answers", linkAs: "eth1"},
		{name: "metrics as an object", route: fmt.Sprintf(underlayRouteVia, "eth0", `,"metrics":{"mtu":1400}`)},
		{name: "unknown MTU form", route: fmt.Sprintf(underlayRouteVia, "eth0", `,"metrics":[{"mtu":"1400"}]`)},
		{name: "locked MTU without a value", route: fmt.Sprintf(underlayRouteVia, "eth0", `,"metrics":[{"mtu":0}]`)},
		{name: "device without MTU", devices: map[string]int{"eth0": 0}},
		{name: "too small for a tunnel", devices: map[string]int{"eth0": 655}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, kernel := newManagedTunnelFixture(t)
			kernel.underlayFail, kernel.underlayRoute, kernel.underlayDevices, kernel.underlayLinkAs =
				tt.fail, tt.route, tt.devices, tt.linkAs

			err := b.connectConfig(context.Background(), vpnTestNS, vpnTestConfig(t, withoutMTU))
			if !errors.Is(err, ErrManagedUnderlayMTU) || !errors.Is(err, ErrManagedUnderlayUnavailable) {
				t.Fatalf("connect: %v", err)
			}

			if kernel.mutations != 0 || kernel.tableCreates != 0 || b.tunnels[vpnTestNS] != nil {
				t.Fatalf("changed something: %d mutations, %d tables, tracked %v",
					kernel.mutations, kernel.tableCreates, b.tunnels[vpnTestNS] != nil)
			}
		})
	}
}

// A failure after a kernel change never reads as untouched, even after the underlay lookup ran.
func TestManagedTunnelLaterFailureIsNotUnderlay(t *testing.T) {
	b, kernel := newManagedTunnelFixture(t)
	kernel.failAdd = true

	err := b.connectConfig(context.Background(), vpnTestNS, vpnTestConfig(t, withoutMTU))
	if !errors.Is(err, ErrManagedTunnelUncertain) || errors.Is(err, ErrManagedUnderlayUnavailable) {
		t.Fatalf("connect: %v", err)
	}

	if len(kernel.underlayLookups) != 1 {
		t.Fatalf("underlay lookups: %d", len(kernel.underlayLookups))
	}
}

func TestManagedUnderlayLookupRefusesInvalidInput(t *testing.T) {
	b, kernel := newManagedTunnelFixture(t)

	for name, call := range map[string]func() (int, error){
		"IPv6 endpoint": func() (int, error) {
			return b.underlayMTULocked(context.Background(), netip.MustParseAddrPort("[2001:db8::7]:51820"), 0xabcd)
		},
		"no port": func() (int, error) {
			return b.underlayMTULocked(context.Background(), netip.MustParseAddrPort("198.51.100.7:0"), 0xabcd)
		},
		"no mark": func() (int, error) {
			return b.underlayMTULocked(context.Background(), registryEndpoint, 0)
		},
	} {
		if _, err := call(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}

	if len(kernel.underlayLookups) != 0 {
		t.Fatalf("looked up: %q", kernel.underlayLookups)
	}
}

// Two tunnels each look the route up with their own mark.
func TestManagedTunnelMTUPerTunnel(t *testing.T) {
	f := newRegistryFixture(t)
	f.deriveMTU = true
	f.kernels[registryNSA].underlayDevices = map[string]int{"eth0": 1360}
	f.connectBoth(t)

	for _, ns := range []string{registryNSA, registryNSB} {
		k, tunnel := f.kernels[ns], f.b.tunnels[ns]
		want := fmt.Sprintf("198.51.100.7 mark 0x%x ipproto udp dport 51820 uid 0", tunnel.mark)

		if len(k.underlayLookups) != 1 || k.underlayLookups[0] != want {
			t.Fatalf("%s: lookups %q, want %q", ns, k.underlayLookups, want)
		}

		f.requireHealthy(t, ns)
	}

	if f.b.tunnels[registryNSA].mark == f.b.tunnels[registryNSB].mark ||
		f.b.tunnels[registryNSA].network.mtu != 1280 || f.b.tunnels[registryNSB].network.mtu != 1420 {
		t.Fatalf("marks %x %x, MTUs %d %d", f.b.tunnels[registryNSA].mark, f.b.tunnels[registryNSB].mark,
			f.b.tunnels[registryNSA].network.mtu, f.b.tunnels[registryNSB].network.mtu)
	}
}
