package agent

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

// heldRouteProbe starts a probe of the route, held inside its first window.
func heldRouteProbe(t *testing.T, b *ManagedTunnelBackend, k *routeKernel) (probed <-chan error, release func()) {
	t.Helper()

	entered, wait, release := holdAt(t)
	routeMultiProbe(t, b, k, func(int) error {
		wait()
		return nil
	})

	probed = k.goErr(func() error {
		_, err := b.ProbeConfiguredMulti(k.ctx, routeLab)
		return err
	})
	await(t, entered, "the probe's window")

	return probed, release
}

// Another lab's single-hop cleanup runs, without waiting, while the route's probe holds a window open.
func TestRouteProbeBesideSingleHopCleanup(t *testing.T) {
	b, k := routeBesideSingleHop(t)
	probed, release := heldRouteProbe(t, b, k)

	cleaned := k.goErr(func() error { return b.CleanupStage(k.ctx, routeOther) })
	if err := await(t, cleaned, "single-hop cleanup"); err != nil {
		t.Fatalf("single-hop cleanup: %v", err)
	}

	release()
	requireDone(t, map[string]<-chan error{"probe": probed})

	if b.tunnels[routeOther] != nil || b.routes[routeLab].exit.unusable() {
		t.Fatal("the probe or the cleanup went wrong beside the other")
	}
}

// The lab's cleanup waits for the guard the route's probe holds; it removes the route only after the
// probe closed both its windows, and leaves the other lab's tunnel.
func TestRouteCleanupWaitsForTheLabsProbe(t *testing.T) {
	b, k := routeBesideSingleHop(t)
	taken := guardTakenAt(b.sealed.manager, routeLab)
	probed, release := heldRouteProbe(t, b, k)

	cleaned := k.goErr(func() error { return b.CleanupStage(k.ctx, routeLab) })
	await(t, taken, "the cleanup's guard wait")

	release()
	requireDone(t, map[string]<-chan error{"probe": probed, "cleanup": cleaned})

	var closes []int

	for i, c := range k.trace {
		if strings.HasPrefix(c, routeLab+" nft delete rule") {
			closes = append(closes, i)
		}
	}

	removed := slices.IndexFunc(k.trace, func(c string) bool { return strings.Contains(c, "link del") })
	if len(closes) != 2 || removed < closes[1] {
		t.Fatalf("windows closed at %v, removal began at %d", closes, removed)
	}

	requireRouteGoneBesideSingleHop(t, b, k)
}

// The route's cleanup waits for the write lock while a traffic window in another lab holds its guard;
// no new guard is given meanwhile, and the removal follows the window.
func TestRouteCleanupWaitsForAnotherLabsWindow(t *testing.T) {
	b, k := routeBesideSingleHop(t)
	other := b.tunnels[routeOther]
	other.expectedIPv4 = netip.MustParseAddr(routeEgressIP)
	entered, wait, release := holdAt(t)

	windowed := k.goErr(func() error {
		return b.WithTrafficWindow(k.ctx, routeOther, other.generation, other.expectedIPv4,
			trafficCaptureUID, time.Now().Add(time.Minute), func(context.Context) error {
				wait()
				return nil
			})
	})
	await(t, entered, "the window")

	cleaned := k.goErr(func() error { return b.CleanupStage(k.ctx, routeLab) })
	waitFor(t, func() bool { return waitingCleanups(b.sealed.manager) != 0 }, "the cleanup's wait")
	requireStillWaiting(t, cleaned, "the cleanup")

	if guard, ok := b.sealed.manager.tryLockTrafficNamespace(routeLab); ok {
		guard()
		t.Fatal("a guard was given while the cleanup waited")
	}

	release()
	requireDone(t, map[string]<-chan error{"window": windowed, "cleanup": cleaned})
	requireRouteGoneBesideSingleHop(t, b, k)
}
