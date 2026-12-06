package agent

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// routeConnectCommands is a successful connect's kernel changes, in order.
func routeConnectCommands(t *testing.T) []string {
	t.Helper()

	b, k := newRouteFixture(t)
	if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); err != nil {
		t.Fatal(err)
	}

	return k.commands
}

func requireRolledBack(t *testing.T, err error) {
	t.Helper()

	if !errors.Is(err, errRouteRolledBack) || errors.Is(err, ErrManagedTunnelUncertain) ||
		errors.Is(err, ErrManagedUnderlayUnavailable) {
		t.Fatalf("not a clean rollback: %v", err)
	}
}

// Each kernel change of a connect fails once, before or after taking effect: the route is rolled back
// completely, and the lab connects afterwards.
func TestRouteRollsBackEveryStep(t *testing.T) {
	ctx := context.Background()

	for i, command := range routeConnectCommands(t) {
		for _, after := range []bool{false, true} {
			if after && command == "netns add "+routeHop {
				continue // TestRouteUnownedHopIsQuarantined
			}

			t.Run(fmt.Sprintf("%02d %s after=%v", i, command, after), func(t *testing.T) {
				b, k := newRouteFixture(t)
				k.failOn(command, after, 1)

				requireRolledBack(t, k.connect(b, vpnTestConfig(t), routeExitConfig(t)))
				requireNoRoute(t, b, k)

				if err := b.Preflight(ctx); err != nil {
					t.Fatalf("preflight after the rollback: %v", err)
				}

				if err := k.connect(b, vpnTestConfig(t), routeExitConfig(t)); err != nil {
					t.Fatalf("connect after the rollback: %v", err)
				}
			})
		}
	}
}

// A failed rollback leaves the route tracked and faulted: preflight and the lab's deletion refuse, and
// CleanupStage resumes the removal.
func TestRouteFailedRollbackStaysTracked(t *testing.T) {
	ctx := context.Background()
	b, k := newRouteFixture(t)

	k.failOn(routeLab+" wg set wg0 peer", false, 1)    // the exit's peer fails the connect
	k.failOn("delete table inet "+routeDrop, false, 1) // and the drop table's removal the rollback

	err := k.connect(b, vpnTestConfig(t), routeExitConfig(t))
	if !errors.Is(err, ErrManagedTunnelUncertain) || errors.Is(err, errRouteRolledBack) {
		t.Fatalf("connect: %v", err)
	}

	r := b.routes[routeLab]
	if r == nil || r.complete || !r.entry.faulted || !r.exit.faulted || !r.exit.linkRemoved || r.entry.linkRemoved {
		t.Fatal("the failed route is not tracked as faulted and half removed")
	}

	if err := b.Preflight(ctx); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("preflight with a faulted route: %v", err)
	}

	if err := b.sealed.Delete(ctx, routeLab); err == nil {
		t.Fatal("lab deleted under a faulted route")
	}

	if err := b.VerifyConfigured(ctx, routeLab); err == nil {
		t.Fatal("a faulted route verified")
	}

	if err := b.CleanupStage(ctx, routeLab); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	requireNoRoute(t, b, k)
}

// "netns add" failed yet created the hop namespace: it is present but not owned, so nothing touches it
// and the route stays tracked until someone inspects it.
func TestRouteUnownedHopIsQuarantined(t *testing.T) {
	ctx := context.Background()
	b, k := newRouteFixture(t)
	k.failOn("netns add "+routeHop, true, 1)

	err := k.connect(b, vpnTestConfig(t), routeExitConfig(t))
	if !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("connect: %v", err)
	}

	if b.routes[routeLab] == nil || !k.present[routeHop] || k.ran("netns delete") {
		t.Fatal("the unowned hop namespace was touched or the route forgotten")
	}

	if err := b.CleanupStage(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) || !k.present[routeHop] {
		t.Fatalf("cleanup of a quarantined route: %v", err)
	}
}

// The request is cancelled right after a "link add" took effect: the link's ifindex is still read, so
// the rollback attributes the unaliased link and removes it.
func TestRouteRollbackOutlivesTheRequest(t *testing.T) {
	for _, add := range []string{"link add egwg0000e001", routeHop + " link add egwg0000e002"} {
		t.Run(add, func(t *testing.T) {
			b, k := newRouteFixture(t)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			k.cancelOn, k.cancel = add, cancel

			requireRolledBack(t, k.connectWith(ctx, b, vpnTestConfig(t), routeExitConfig(t)))
			requireNoRoute(t, b, k)
		})
	}
}
