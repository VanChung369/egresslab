package agent

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

// The inventory right after "link add" fails: the rollback reads it again under the same lock and
// removes the link. If that read fails too, the unaliased link cannot be attributed, so it is left and
// the route stays tracked, as a single-hop tunnel's would be.
func TestRouteNewLinkInventoryFails(t *testing.T) {
	for add, ns := range map[string]string{"link add egwg0000e001": "", routeHop + " link add egwg0000e002": routeLab} {
		link := "egwg0000e00" + add[len(add)-1:]

		t.Run(add+" once", func(t *testing.T) {
			b, k := newRouteFixture(t)
			k.armOn, k.armReads = add, 1

			requireRolledBack(t, k.connect(b, vpnTestConfig(t), routeExitConfig(t)))
			requireNoRoute(t, b, k)
		})

		t.Run(add+" twice", func(t *testing.T) {
			b, k := newRouteFixture(t)
			k.armOn, k.armReads = add, 2

			if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); !errors.Is(err, ErrManagedTunnelUncertain) {
				t.Fatalf("connect: %v", err)
			}

			if b.routes[routeLab] == nil || k.find(ns, link) == nil || k.ran("link del") {
				t.Fatal("the unattributed link was removed or the route forgotten")
			}
		})
	}
}

// "link add" reports success but no link appears: the link counts as seen, so its absence later is
// no proof of removal.
func TestRouteCreatedLinkMissingIsUncertain(t *testing.T) {
	b, k := newRouteFixture(t)
	k.lostOn = routeHop + " link add egwg0000e002"

	if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("connect: %v", err)
	}

	if r := b.routes[routeLab]; r == nil || !r.exit.linkSeen || r.exit.linkRemoved {
		t.Fatal("the missing link was taken as removed")
	}
}

// Once aliased, a link is no longer attributed by the ifindex it had: an unaliased link reusing that
// index is someone else's.
func TestRouteStaleIndexIsNotAttributed(t *testing.T) {
	b, k := connectedRoute(t)

	stray := &routeLink{ns: "", name: labWGInterface, index: k.find(routeHop, labWGInterface).index}
	k.links = append(k.links, stray)

	if err := b.CleanupStage(context.Background(), routeLab); err != nil {
		t.Fatal(err)
	}

	if b.routes[routeLab] != nil || len(k.links) != 1 || k.links[0] != stray {
		t.Fatal("the stray link was attributed to the route")
	}
}

// A table present under the route's name that the route never tried to create is not removed.
func TestRouteLeavesATableItNeverCreated(t *testing.T) {
	ctx := context.Background()
	b, k := newRouteFixture(t)

	foreign, err := underlayRules(routeUL, 0xe0ff, netip.MustParseAddrPort("198.51.100.9:51820"))
	if err != nil {
		t.Fatal(err)
	}

	k.tables[routeUL] = foreign
	k.failOn("netns add "+routeHop, false, 1)

	requireRolledBack(t, k.connect(b, vpnTestConfig(t), routeExitConfig(t)))

	if b.routes[routeLab] != nil || k.tables[routeUL] != foreign || k.ran("delete table") {
		t.Fatal("a table the route never created was removed")
	}

	if err := b.Preflight(ctx); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("preflight with the leftover table: %v", err)
	}
}

// The route's create collided with a table already there: it does not hold the route's rules, so it is
// kept and the route stays tracked.
func TestRouteKeepsACollidingTable(t *testing.T) {
	ulRules, err := underlayRules(routeUL, 0xe0ff, netip.MustParseAddrPort("198.51.100.9:51820"))
	if err != nil {
		t.Fatal(err)
	}

	dropRules, err := exitDropRules(routeDrop, 0xe0ff)
	if err != nil {
		t.Fatal(err)
	}

	for table, foreign := range map[string]string{routeUL: ulRules, routeDrop: dropRules} {
		t.Run(table, func(t *testing.T) {
			b, k := newRouteFixture(t)
			k.tables[table] = foreign

			if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); !errors.Is(err, ErrManagedTunnelUncertain) {
				t.Fatalf("connect: %v", err)
			}

			if b.routes[routeLab] == nil || k.tables[table] != foreign || k.ran("delete table inet "+table) {
				t.Fatal("the colliding table was removed or the route forgotten")
			}
		})
	}
}

// A request cancelled before "link del" can start does not count as a delete issued.
func TestRouteCancelledDeleteIsNotIssued(t *testing.T) {
	b, k := connectedRoute(t)
	r := b.routes[routeLab]

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	k.onInventory = func(ns string) {
		if ns == routeHop {
			cancel()
		}
	}

	b.sealed.manager.mu.Lock()
	err := b.removeRouteLinkLocked(ctx, r, r.exit)
	b.sealed.manager.mu.Unlock()

	if !errors.Is(err, context.Canceled) || r.exit.deleteIssued || k.ran("link del") {
		t.Fatalf("remove: %v, delete issued %v", err, r.exit.deleteIssued)
	}
}
