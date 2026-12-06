package agent

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// retirableRoute: a connected route whose namespaces retire with a short wait.
func retirableRoute(t *testing.T) (*ManagedTunnelBackend, *routeKernel, *fakeIdentity) {
	t.Helper()

	b, k := connectedRoute(t)
	b.sealed.manager.retireWait = 30 * time.Millisecond

	return b, k, fakeIdentityOf(b.sealed.manager)
}

// die ends every held namespace, and the links of the one that was at name.
func (k *routeKernel) die(id *fakeIdentity, name string) {
	id.unpinAll()
	k.links = slices.DeleteFunc(k.links, func(l *routeLink) bool { return l.ns == name })
}

func requireRouteKept(t *testing.T, b *ManagedTunnelBackend, k *routeKernel, err error) {
	t.Helper()

	if !errors.Is(err, ErrNetNSStateUncertain) || b.routes[routeLab] == nil || k.ran("link del") {
		t.Fatalf("route not kept: %v", err)
	}
}

// requireQuarantined: the route stays with the root table its vanished link's socket may still use.
func requireQuarantined(t *testing.T, b *ManagedTunnelBackend, k *routeKernel, err error, table string) {
	t.Helper()

	if _, kept := k.tables[table]; !errors.Is(err, ErrManagedTunnelUncertain) || b.routes[routeLab] == nil || !kept {
		t.Fatalf("not quarantined: %v", err)
	}
}

func requireNothingRetiring(t *testing.T, b *ManagedTunnelBackend) {
	t.Helper()

	if len(b.sealed.manager.retiring) != 0 {
		t.Fatalf("still retiring: %v", b.sealed.manager.retiring)
	}
}

// The hop loses its name outside the helper, still held: the route stays, untouched, until the hop is
// proven dead. Its entry link vanished, which proves nothing, so the entry's table stays.
func TestRouteHopLostItsName(t *testing.T) {
	b, k, id := retirableRoute(t)
	ctx := context.Background()
	table := b.routes[routeLab].entry.table

	id.pin(routeHop, true)
	delete(k.present, routeHop)

	for range 2 {
		requireRouteKept(t, b, k, b.CleanupStage(ctx, routeLab))
	}

	k.die(id, routeHop)

	for range 2 {
		requireQuarantined(t, b, k, b.CleanupStage(ctx, routeLab), table)
	}

	if k.ran("netns delete") {
		t.Fatal("unlinked a name already gone")
	}
}

// The lab's name now holds another namespace. While the original may live the route stays; once it is
// dead the exit link has vanished, so the route and its drop table stay.
func TestRouteLabReplaced(t *testing.T) {
	b, k, id := retirableRoute(t)
	ctx := context.Background()
	table := b.routes[routeLab].dropTable

	id.pin(routeLab, true)
	id.replace(routeLab, false)
	requireRouteKept(t, b, k, b.CleanupStage(ctx, routeLab))

	k.die(id, routeLab)

	requireQuarantined(t, b, k, b.CleanupStage(ctx, routeLab), table)

	if !k.present[routeHop] || !k.present[routeLab] || k.ran("link del") {
		t.Fatal("route partly removed")
	}
}

// The entry's "link del" fails and leaves it, then the hop loses its name and dies: the link is missing
// only because the hop is no longer listed, which proves nothing, so the entry's table stays.
func TestRouteFailedDeleteThenHopDied(t *testing.T) {
	b, k, id := retirableRoute(t)
	ctx := context.Background()
	table := b.routes[routeLab].entry.table

	k.failOn(routeHop+" link del", false, 1)

	if err := b.CleanupStage(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("failed delete: %v", err)
	}

	delete(k.present, routeHop)
	k.die(id, routeHop)

	for range 2 {
		requireQuarantined(t, b, k, b.CleanupStage(ctx, routeLab), table)
	}
}

// Cancelled right after the hop's unlink, with the hop still held: the route stays tracked; the retry
// settles the hop without unlinking again and retires the route.
func TestRouteCancelledAfterHopUnlink(t *testing.T) {
	b, k, id := retirableRoute(t)
	ctx, cancel := context.WithCancel(context.Background())

	id.pin(routeHop, true)
	k.onChange = func(command string) {
		if command == "netns delete "+routeHop {
			cancel()
		}
	}

	err := b.CleanupStage(ctx, routeLab)
	if _, retiring := b.sealed.manager.retiring[routeHop]; err == nil || !retiring || b.routes[routeLab] == nil {
		t.Fatalf("cancelled cleanup: %v", err)
	}

	k.onChange = nil
	k.die(id, routeHop)
	k.clearLog()

	if err := b.CleanupStage(context.Background(), routeLab); err != nil {
		t.Fatalf("retry: %v", err)
	}

	requireNoRoute(t, b, k)
	requireNothingRetiring(t, b)

	if k.ran("netns delete") {
		t.Fatal("unlinked again")
	}
}
