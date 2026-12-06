package agent

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func connectedRoute(t *testing.T) (*ManagedTunnelBackend, *routeKernel) {
	t.Helper()

	b, k := newRouteFixture(t)
	if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); err != nil {
		t.Fatal(err)
	}

	k.clearLog()

	return b, k
}

// An inventory failing right after a "link del" stops the removal; the next attempt resumes and proves
// the link gone.
func TestRouteRemovalResumesAfterAFailedReadback(t *testing.T) {
	ctx := context.Background()
	b, k := connectedRoute(t)
	k.armOn, k.armReads = "link del", 1

	if err := b.CleanupStage(ctx, routeLab); err == nil {
		t.Fatal("removal went on without proof")
	}

	r := b.routes[routeLab]
	if r == nil || !r.exit.deleteIssued || r.exit.linkRemoved || k.find(routeLab, labWGInterface) != nil {
		t.Fatal("the first attempt should have deleted the exit link without proof")
	}

	k.armReads = 0

	if err := b.CleanupStage(ctx, routeLab); err != nil {
		t.Fatalf("resumed removal: %v", err)
	}

	requireNoRoute(t, b, k)
}

// A link gone without a "link del" of ours proves nothing: the route stays quarantined.
func TestRouteVanishedLinkIsUncertain(t *testing.T) {
	ctx := context.Background()
	b, k := connectedRoute(t)

	k.links = slices.DeleteFunc(k.links, func(l *routeLink) bool { return l.ns == routeLab })

	for range 2 {
		if err := b.CleanupStage(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("cleanup: %v", err)
		}
	}

	if b.routes[routeLab] == nil || !k.present[routeHop] || k.ran("delete table") {
		t.Fatal("removal went past the vanished link")
	}
}

// A device in the lab or hop namespace that is not the route's, even one carrying the exit's alias,
// stops the removal before any delete.
func TestRouteRemovalRefusesAnUnattributedDevice(t *testing.T) {
	for name, link := range map[string]routeLink{
		"alias copy":     {ns: routeHop, name: "egwg0000ffff", index: 99},
		"unknown device": {ns: routeHop, name: "dummy0", index: 98},
		"lab device":     {ns: routeLab, name: "dummy0", index: 98},
	} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)

			if name == "alias copy" {
				link.alias = k.find(routeLab, labWGInterface).alias
			}

			k.links = append(k.links, &link)

			if err := b.CleanupStage(context.Background(), routeLab); !errors.Is(err, ErrManagedTunnelUncertain) ||
				k.ran("link del") || b.routes[routeLab] == nil {
				t.Fatalf("cleanup: %v", err)
			}
		})
	}
}

// A failed probe cannot delete the hop namespace under its read lock: it faults the route and leaves the
// removal to CleanupStage.
func TestRouteFailedProbeDefersCleanup(t *testing.T) {
	ctx := context.Background()
	b, k := connectedRoute(t)
	r := b.routes[routeLab]

	err := b.cleanupFailedProbe(r.exit)
	if !errors.Is(err, ErrManagedTunnelUncertain) || !errors.Is(err, errRouteCleanupDeferred) || len(k.commands) != 0 {
		t.Fatalf("probe cleanup: %v", err)
	}

	if !r.entry.faulted || !r.exit.faulted || !r.exit.unusable() {
		t.Fatal("route not faulted")
	}

	if err := b.VerifyConfigured(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("verify a faulted route: %v", err)
	}

	if err := b.CleanupStage(ctx, routeLab); err != nil {
		t.Fatal(err)
	}

	requireNoRoute(t, b, k)
}

// A removal stopped after the exit link was proven gone resumes past it; if that link comes back
// meanwhile, the resumed attempt refuses instead of retiring the route over it.
func TestRouteRemovalRefusesAReappearedLink(t *testing.T) {
	ctx := context.Background()
	b, k := connectedRoute(t)
	exit := *k.find(routeLab, labWGInterface)

	k.failOn("delete table inet "+routeDrop, false, 1)

	if err := b.CleanupStage(ctx, routeLab); err == nil || !b.routes[routeLab].exit.linkRemoved {
		t.Fatalf("first attempt: %v", err)
	}

	k.links = append(k.links, &exit)

	if err := b.CleanupStage(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) || b.routes[routeLab] == nil ||
		k.ran("netns delete") {
		t.Fatalf("resumed attempt: %v", err)
	}
}

// Both links are proven removed but the hop namespace cannot go while a process is in it; the exit
// link reappears before the retry, which refuses instead of deleting the hop and retiring the route.
func TestRouteRetryAfterBothLinksRefusesAReappearedLink(t *testing.T) {
	ctx := context.Background()
	b, k := connectedRoute(t)
	exit := *k.find(routeLab, labWGInterface)
	k.pids = map[string]string{routeHop: "4321\n"}

	err := b.CleanupStage(ctx, routeLab)
	if r := b.routes[routeLab]; !errors.Is(err, ErrNetNSBusy) || !r.entry.linkRemoved || !r.exit.linkRemoved {
		t.Fatalf("first attempt: %v", err)
	}

	k.pids = nil
	k.links = append(k.links, &exit)

	if err := b.CleanupStage(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) || b.routes[routeLab] == nil ||
		!k.present[routeHop] {
		t.Fatalf("retry: %v", err)
	}
}

// The exit link comes back while the hop namespace is deleted, after both links were proven gone: the
// last inventory refuses, and the route stays tracked.
func TestRouteRemovalRefusesALinkBackDuringHopDeletion(t *testing.T) {
	b, k := connectedRoute(t)
	exit := *k.find(routeLab, labWGInterface)

	k.onChange = func(command string) {
		if command == "netns delete "+routeHop {
			k.links = append(k.links, &exit)
		}
	}

	if err := b.CleanupStage(context.Background(), routeLab); !errors.Is(err, ErrManagedTunnelUncertain) ||
		b.routes[routeLab] == nil || k.present[routeHop] {
		t.Fatalf("cleanup: %v", err)
	}
}
