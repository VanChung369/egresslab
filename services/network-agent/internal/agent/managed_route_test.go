package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// requireOrder: each fragment appears in a later change or readback than the one before it.
func (k *routeKernel) requireOrder(t *testing.T, fragments ...string) {
	t.Helper()

	at := 0

	for _, fragment := range fragments {
		for at < len(k.trace) && !strings.Contains(k.trace[at], fragment) {
			at++
		}

		if at == len(k.trace) {
			t.Fatalf("%q missing or out of order in %q", fragment, k.trace)
		}

		at++
	}
}

// requireNoRoute: nothing tracked and nothing of the route left in the kernel.
func requireNoRoute(t *testing.T, b *ManagedTunnelBackend, k *routeKernel) {
	t.Helper()

	_, hopOwned := b.sealed.manager.owned[routeHop]

	if b.routes[routeLab] != nil || b.tunnels[routeLab] != nil || b.tunnels[routeHop] != nil || hopOwned ||
		len(b.vpn.underlay) != 0 {
		t.Fatal("route still tracked")
	}

	if k.present[routeHop] || len(k.links) != 0 || len(k.tables) != 0 {
		t.Fatalf("left in the kernel: hop %v, links %d, tables %v", k.present[routeHop], len(k.links), k.tables)
	}
}

func TestRouteConnectAndRemove(t *testing.T) {
	b, k := newRouteFixture(t)
	ctx := context.Background()

	if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); err != nil {
		t.Fatal(err)
	}

	r := b.routes[routeLab]
	if r == nil || !r.complete || b.tunnels[routeHop] != r.entry || b.tunnels[routeLab] != r.exit {
		t.Fatal("route not tracked")
	}

	if r.entry.network.mtu != 1280 || r.exit.network.mtu != 1200 || k.wg[routeLab].mtu != "1200" {
		t.Fatalf("MTUs: entry %d, exit %d", r.entry.network.mtu, r.exit.network.mtu)
	}

	// The exit's socket never runs without its drop table and permits, each read back, and the lab's
	// inventory just before.
	k.requireOrder(t, "netns add "+routeHop, "create table inet "+routeUL, "link add egwg0000e001",
		"create table inet "+routeDrop, "read table "+routeDrop, routeHop+" nft add rule", "read ruleset "+routeHop,
		"read links "+routeLab, routeHop+" link add egwg0000e002 netns "+routeLab)

	if k.wg[routeHop].endpoint != "198.51.100.7:51820" || k.wg[routeLab].endpoint != routeExit {
		t.Fatal("peer endpoints")
	}

	if err := b.Preflight(ctx); err != nil {
		t.Fatalf("preflight: %v", err)
	}

	if err := b.VerifyConfigured(ctx, routeLab); err != nil {
		t.Fatalf("verify: %v", err)
	}

	if err := b.sealed.Delete(ctx, routeLab); err == nil || !strings.Contains(err.Error(), "still has a route") {
		t.Fatalf("lab deleted under its route: %v", err)
	}

	k.clearLog()

	if err := b.CleanupStage(ctx, routeLab); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	k.requireOrder(t, routeLab+" link del dev wg0", "delete table inet "+routeDrop, routeHop+" link del dev wg0",
		"delete table inet "+routeUL, "netns delete "+routeHop)
	requireNoRoute(t, b, k)

	if err := b.Preflight(ctx); err != nil {
		t.Fatalf("preflight after removal: %v", err)
	}
}

func TestRouteRefusesIPv6ConfigurationOnLowMTUTunnel(t *testing.T) {
	b, k := newRouteFixture(t)
	ctx := context.Background()
	if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); err != nil {
		t.Fatal(err)
	}

	manager := b.sealed.manager
	run := manager.run
	manager.run = func(ctx context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "-n "+routeLab+" -json -6 netconf show" {
			return []byte(`[{"family":"inet6","interface":"all"},{"family":"inet6","interface":"default"},{"family":"inet6","interface":"lo"},{"family":"inet6","interface":"wg0"}]`), nil
		}
		return run(ctx, args...)
	}
	if err := b.VerifyConfigured(ctx, routeLab); !errors.Is(err, ErrIPv6Isolation) {
		t.Fatalf("unexpected IPv6 configuration: %v", err)
	}
}

// Every exported method names a lab; none touches a hop namespace.
func TestRouteHopNamesRefused(t *testing.T) {
	b, k := newRouteFixture(t)
	ctx := context.Background()

	if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); err != nil {
		t.Fatal(err)
	}

	k.commands, k.calls = nil, 0

	for name, call := range map[string]func() error{
		"connect":    func() error { return b.ConnectStage(ctx, "profile_1", routeHop, "stage_1") },
		"verify":     func() error { return b.VerifyConfigured(ctx, routeHop) },
		"disconnect": func() error { return b.Disconnect(ctx, routeHop) },
		"cleanup":    func() error { return b.CleanupStage(ctx, routeHop) },
	} {
		if err := call(); err == nil {
			t.Errorf("%s accepted the hop namespace", name)
		}
	}

	if k.calls != 0 || len(k.commands) != 0 || b.routes[routeLab] == nil || b.routes[routeLab].entry.faulted {
		t.Fatalf("hop name reached the kernel or the route: %d calls", k.calls)
	}
}

func TestRouteDisconnectRemovesTheRoute(t *testing.T) {
	b, k := newRouteFixture(t)

	if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); err != nil {
		t.Fatal(err)
	}

	// Disconnect on the lab removes the whole route, hop namespace included.
	if err := b.Disconnect(context.Background(), routeLab); err != nil {
		t.Fatal(err)
	}

	requireNoRoute(t, b, k)

	if err := b.Disconnect(context.Background(), routeLab); !errors.Is(err, ErrNoManagedTunnel) {
		t.Fatalf("second disconnect: %v", err)
	}
}
