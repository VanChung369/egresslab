package agent

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// connectSingleHop connects a single-hop tunnel in ns, as ConnectStage does after its vault read.
func connectSingleHop(t *testing.T, b *ManagedTunnelBackend, ns string) error {
	t.Helper()

	b.sealed.manager.mu.Lock()
	defer b.sealed.manager.mu.Unlock()

	return b.connectConfigLocked(context.Background(), ns, vpnTestConfig(t))
}

// Preflight refuses a route the kernel no longer matches, and never faults, repairs or removes it.
// VerifyConfigured refuses it too, and faults it.
func TestRoutePreflightRefusesDrift(t *testing.T) {
	ctx := context.Background()

	for name, drift := range map[string]func(*routeKernel){
		"drop table gone":     func(k *routeKernel) { delete(k.tables, routeDrop) },
		"entry table gone":    func(k *routeKernel) { delete(k.tables, routeUL) },
		"hop namespace gone":  func(k *routeKernel) { delete(k.present, routeHop) },
		"permits gone":        func(k *routeKernel) { k.rulesets[routeHop] = sealedRulesetFixture(k.t) },
		"exit fwmark":         func(k *routeKernel) { k.wg[routeLab].fwmark = "0x0000e009" },
		"entry endpoint":      func(k *routeKernel) { k.wg[routeHop].endpoint = "198.51.100.8:51820" },
		"exit endpoint":       func(k *routeKernel) { k.wg[routeLab].endpoint = "1.0.0.8:51820" },
		"exit path device":    func(k *routeKernel) { k.hopRoute = `[{"dst":"1.0.0.9","dev":"lo","prefsrc":"10.2.0.2"}]` },
		"exit path source":    func(k *routeKernel) { k.hopRoute = `[{"dst":"1.0.0.9","dev":"wg0","prefsrc":"10.2.0.3"}]` },
		"exit link in hop":    func(k *routeKernel) { k.find(routeLab, labWGInterface).ns = routeHop },
		"extra device in hop": func(k *routeKernel) { k.links = append(k.links, &routeLink{ns: routeHop, name: "dummy0", index: 98}) },
	} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)
			drift(k)

			r := b.routes[routeLab]

			if err := b.Preflight(ctx); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("preflight: %v", err)
			}

			if len(k.commands) != 0 || r.entry.faulted || r.exit.faulted || b.routes[routeLab] != r {
				t.Fatal("preflight changed the route")
			}

			if err := b.VerifyConfigured(ctx, routeLab); err == nil || !r.exit.unusable() {
				t.Fatalf("verify: %v", err)
			}
		})
	}
}

// A leftover drop table no route owns is not attributed to the tracked one.
func TestRoutePreflightRefusesALeftoverDropTable(t *testing.T) {
	b, k := connectedRoute(t)

	script, err := exitDropRules("egresslab_xd_00000000000000bb", 0xe009)
	if err != nil {
		t.Fatal(err)
	}

	k.tables["egresslab_xd_00000000000000bb"] = script

	if err := b.Preflight(context.Background()); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("preflight: %v", err)
	}
}

// A single-hop tunnel and a route live side by side: distinct marks and tables, each removed alone.
func TestRouteBesideASingleHopTunnel(t *testing.T) {
	ctx := context.Background()
	b, k := connectedRoute(t)

	if err := connectSingleHop(t, b, routeOther); err != nil {
		t.Fatal(err)
	}

	r, single := b.routes[routeLab], b.tunnels[routeOther]
	if single.route != nil || slices.Contains([]uint32{r.entry.mark, r.exit.mark}, single.mark) ||
		single.generation == r.generation {
		t.Fatal("the single-hop tunnel shares the route's records")
	}

	if err := b.Preflight(ctx); err != nil {
		t.Fatalf("preflight: %v", err)
	}

	if err := b.CleanupStage(ctx, routeOther); err != nil {
		t.Fatal(err)
	}

	if err := b.VerifyConfigured(ctx, routeLab); err != nil {
		t.Fatalf("route after the single-hop removal: %v", err)
	}

	if err := b.CleanupStage(ctx, routeLab); err != nil {
		t.Fatal(err)
	}

	requireNoRoute(t, b, k)
}

// Refusals decided before the first kernel change: nothing is created or tracked.
func TestRouteRefusedBeforeAnyChange(t *testing.T) {
	entryAt := func(edit string) [2]string { return [2]string{"198.51.100.7:51820", edit} }
	exitAt := func(edit string) [2]string { return [2]string{routeExit, edit} }

	for name, tt := range map[string]struct {
		entry, exit [2]string
		want        error
	}{
		"private exit":   {exit: exitAt("10.0.0.9:51820"), want: ErrUnsupportedTunnelConfig},
		"exit DNS name":  {exit: exitAt("vpn.example.com:51820"), want: ErrUnsupportedTunnelConfig},
		"exit port 53":   {exit: exitAt("1.0.0.9:53"), want: ErrUnsupportedTunnelConfig},
		"exit port 853":  {exit: exitAt("1.0.0.9:853"), want: ErrUnsupportedTunnelConfig},
		"one server":     {entry: entryAt("1.0.0.9:51821"), want: ErrUnsupportedTunnelConfig},
		"entry MTU":      {entry: [2]string{"MTU = 1280", "MTU = 1421"}, want: ErrUnsupportedTunnelConfig},
		"no exit pin":    {exit: exitAt("[2001:db8::9]:51820"), want: ErrUnsupportedTunnelConfig},
		"busy lab":       {want: ErrManagedTunnelBusy},
		"existing route": {want: ErrManagedTunnelBusy},
	} {
		t.Run(name, func(t *testing.T) {
			b, k := newRouteFixture(t)

			switch name {
			case "busy lab":
				if err := connectSingleHop(t, b, routeLab); err != nil {
					t.Fatal(err)
				}
			case "existing route":
				if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); err != nil {
					t.Fatal(err)
				}
			}

			before, tracked := len(k.commands), len(b.tunnels)

			err := k.connect(b, vpnTestConfig(t, tt.entry), routeExitConfig(t, tt.exit))
			if !errors.Is(err, tt.want) || len(k.commands) != before || len(b.tunnels) != tracked {
				t.Fatalf("connect: %v, %d changes", err, len(k.commands)-before)
			}
		})
	}
}

// Refusals the exit's lookup decides once the entry exists: the route is rolled back.
func TestRouteExitRefusedAfterTheEntry(t *testing.T) {
	for name, tt := range map[string]struct {
		hopRoute, mtu, cause string
	}{
		"exit MTU":      {mtu: "MTU = 1201\n", cause: "above the derived"},
		"not via entry": {hopRoute: `[{"dst":"1.0.0.9","dev":"lo","prefsrc":"10.2.0.2"}]`, cause: "not routed through"},
		"other source":  {hopRoute: `[{"dst":"1.0.0.9","dev":"wg0","prefsrc":"10.2.0.3"}]`, cause: "not routed through"},
	} {
		t.Run(name, func(t *testing.T) {
			b, k := newRouteFixture(t)
			k.hopRoute = tt.hopRoute

			exit := routeExitConfig(t, [2]string{"[Peer]", tt.mtu + "\n[Peer]"})

			err := k.connect(b, vpnTestConfig(t), exit)
			requireRolledBack(t, err)

			if !strings.Contains(err.Error(), tt.cause) || k.ran(routeHop+" link add") {
				t.Fatalf("connect: %v", err)
			}

			requireNoRoute(t, b, k)
		})
	}
}

// Records a healthy route never produces: a third tunnel pointing at the route, a route tunnel under the
// other namespace's name, an underlay record disagreeing with the entry's peer.
func TestRoutePreflightRefusesInconsistentRecords(t *testing.T) {
	b, k := connectedRoute(t)
	r := b.routes[routeLab]

	for name, ok := range map[string]bool{
		"third tunnel":   b.inTrackedRouteLocked(routeOther, &managedTunnel{namespace: routeOther, route: r}),
		"entry as lab":   b.inTrackedRouteLocked(routeLab, r.entry),
		"exit as hop":    b.inTrackedRouteLocked(routeHop, r.exit),
		"hop single-hop": b.inTrackedRouteLocked(routeHop, &managedTunnel{namespace: routeHop}),
	} {
		if ok {
			t.Errorf("%s accepted", name)
		}
	}

	// The table matches the record and wg0 the peer: only the two records disagree.
	underlay := b.vpn.underlay[routeHop]
	underlay.endpoint = netip.MustParseAddrPort("198.51.100.8:51820")
	b.vpn.underlay[routeHop] = underlay

	script, err := underlayRules(routeUL, underlay.mark, underlay.endpoint)
	if err != nil {
		t.Fatal(err)
	}

	k.tables[routeUL] = script

	if err := b.Preflight(context.Background()); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("preflight with a disagreeing underlay record: %v", err)
	}
}

// A process in the hop namespace, or an unreadable process inventory there, refuses the route at every
// verification, and the exit's peer is never set at connect.
func TestRouteRefusesAProcessInTheHop(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*routeKernel)
		want error
	}{
		"process":    {func(k *routeKernel) { k.pids = map[string]string{routeHop: "4321\n"} }, ErrNetNSBusy},
		"unreadable": {func(k *routeKernel) { k.pidsFail = routeHop }, errInjectedPids},
	} {
		t.Run(name+" at connect", func(t *testing.T) {
			b, k := newRouteFixture(t)
			c.set(k)

			// The busy hop namespace cannot be deleted either, so the route stays tracked.
			err := k.connect(b, vpnTestConfig(t), routeExitConfig(t))
			if !errors.Is(err, c.want) || !errors.Is(err, ErrManagedTunnelUncertain) || b.routes[routeLab] == nil ||
				k.ran(routeLab+" wg set wg0 peer") {
				t.Fatalf("connect: %v", err)
			}
		})

		t.Run(name+" after connect", func(t *testing.T) {
			b, k := connectedRoute(t)
			c.set(k)

			if err := b.Preflight(context.Background()); !errors.Is(err, ErrRecoveryRequired) || !errors.Is(err, c.want) {
				t.Fatalf("preflight: %v", err)
			}

			if err := b.VerifyConfigured(context.Background(), routeLab); !errors.Is(err, c.want) {
				t.Fatalf("verify: %v", err)
			}
		})
	}
}
