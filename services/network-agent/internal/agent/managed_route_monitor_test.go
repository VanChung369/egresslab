package agent

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

func TestMonitoredRouteExit(t *testing.T) {
	for _, tt := range []struct {
		name      string
		want      error
		asked     int
		faulted   bool
		uncertain bool
	}{
		{name: "success", asked: 2},
		{name: "missing pin", want: ErrManagedTunnelUncertain},
		{name: "wrong pin", want: ErrManagedTunnelUncertain},
		{name: "entry pin", want: ErrManagedTunnelUncertain},
		{name: "wrong requested generation", want: ErrManagedTunnelGenerationMismatch},
		{name: "contradictory entry generation", want: ErrManagedTunnelGenerationMismatch},
		{name: "stale entry handshake", want: ErrManagedHandshake, asked: 2, faulted: true},
		{name: "stale exit handshake", want: ErrManagedHandshake, asked: 2, faulted: true},
		{name: "busy hop", want: ErrNetNSBusy, faulted: true},
		{name: "drifted hop firewall", want: ErrManagedProbeFailed, faulted: true},
		{name: "wrong exit path", want: ErrManagedProbeFailed, faulted: true},
		{name: "source disagreement", want: ErrManagedStickyIPChanged, asked: 2, faulted: true},
		{name: "source unanswered", want: ErrManagedProbeSourceUnavailable, asked: 1},
		{name: "cleanup uncertain", want: ErrProbeCleanup, asked: 1, faulted: true, uncertain: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, k := connectedRoute(t)
			asked := routeMultiProbe(t, b, k, func(int) error {
				if tt.name == "source unanswered" {
					return ErrManagedProbeNoAnswer
				}
				return nil
			})
			route := b.routes[routeLab]
			expectedIP := netip.MustParseAddr(routeEgressIP)
			route.exit.expectedIPv4 = expectedIP
			generation := route.generation
			older := k.setHandshake(routeHop, "", time.Minute)
			b.multiProbe.entryRun = func(context.Context, string, managedProbeHTTPSource) ([]byte, error) {
				t.Fatal("monitor invoked the entry worker")
				return nil, nil
			}

			switch tt.name {
			case "missing pin":
				route.exit.expectedIPv4 = netip.Addr{}
			case "wrong pin":
				expectedIP = netip.MustParseAddr("8.8.8.8")
			case "entry pin":
				route.entry.expectedIPv4 = netip.MustParseAddr("8.8.8.8")
			case "wrong requested generation":
				generation = "tunnelgen_ffffffffffffffffffffffffffffffff"
			case "contradictory entry generation":
				route.entry.generation = "tunnelgen_ffffffffffffffffffffffffffffffff"
			case "stale entry handshake":
				k.setHandshake(routeHop, "", maxManagedHandshakeAge+time.Second)
			case "stale exit handshake":
				k.setHandshake(routeLab, "", maxManagedHandshakeAge+time.Second)
			case "busy hop":
				k.pids = map[string]string{routeHop: "4321\n"}
			case "drifted hop firewall":
				k.rulesets[routeHop] = sealedRulesetFixture(t)
			case "wrong exit path":
				k.hopRoute = `[{"dst":"1.0.0.9","dev":"eth0","prefsrc":"10.2.0.2","flags":[],"uid":0,"cache":[]}]`
			case "source disagreement":
				run := b.multiProbe.run
				b.multiProbe.run = func(ctx context.Context, ns string, source managedProbeHTTPSource) ([]byte, error) {
					body, err := run(ctx, ns, source)
					if err == nil && len(*asked) == 2 {
						body = syntheticSourceBody(source, "8.8.8.8")
					}
					return body, err
				}
			case "cleanup uncertain":
				k.failures = []*routeFailure{{match: routeLab + " nft delete rule", times: 1}}
			}

			entryPin, exitPin := route.entry.expectedIPv4, route.exit.expectedIPv4
			result, err := b.ProbeMonitoredRouteExit(context.Background(), routeLab, generation, expectedIP, nil)
			if !errors.Is(err, tt.want) || len(*asked) != tt.asked || k.opened[routeHop] != 0 ||
				route.entry.expectedIPv4 != entryPin || route.exit.expectedIPv4 != exitPin {
				t.Fatalf("unexpected monitor outcome: %+v, %v, sources %v", result, err, *asked)
			}
			if tt.uncertain {
				if !b.sealed.firewall.isDrifted(routeLab) || len(k.windows) != 1 ||
					!errors.Is(err, ErrManagedTunnelUncertain) {
					t.Fatal("uncertain cleanup did not retain and quarantine the timed window")
				}
			} else if len(k.windows) != 0 {
				t.Fatal("monitor left a probe window open")
			}
			if route.entry.unusable() != tt.faulted || route.exit.unusable() != tt.faulted {
				t.Fatal("monitor left the route in an unexpected state")
			}
			if tt.want == nil {
				if result.IPv4 != expectedIP || result.TunnelGeneration != generation || result.HandshakeAt.Unix() != older {
					t.Fatalf("incomplete route monitor evidence: %+v", result)
				}
			} else if result.IPv4.IsValid() || len(result.Sources) != 0 {
				t.Fatalf("monitor published evidence on failure: %+v", result)
			}
		})
	}
}
