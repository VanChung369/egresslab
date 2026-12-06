package agent

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// routeBesideSingleHop is a connected route in routeLab and a single-hop tunnel in routeOther.
func routeBesideSingleHop(t *testing.T) (*ManagedTunnelBackend, *routeKernel) {
	t.Helper()

	b, k := connectedRoute(t)
	if err := connectSingleHop(t, b, routeOther); err != nil {
		t.Fatal(err)
	}

	return b, k
}

// requireRouteGoneBesideSingleHop: nothing of the route is tracked or left; the single-hop tunnel
// still verifies, and the preflight passes.
func requireRouteGoneBesideSingleHop(t *testing.T, b *ManagedTunnelBackend, k *routeKernel) {
	t.Helper()

	k.gate = nil
	ctx := context.Background()

	if b.routes[routeLab] != nil || b.tunnels[routeLab] != nil || b.tunnels[routeHop] != nil || k.present[routeHop] ||
		slices.ContainsFunc(k.links, func(l *routeLink) bool { return l.ns != routeOther }) || len(k.tables) != 1 {
		t.Fatal("route left behind")
	}

	if err := b.VerifyConfigured(ctx, routeOther); err != nil {
		t.Fatalf("single-hop tunnel: %v", err)
	}

	if err := b.Preflight(ctx); err != nil {
		t.Fatalf("preflight: %v", err)
	}
}

// cleanupBehindAnotherLab pauses a verification of routeOther, which holds its guard, and starts the
// route's cleanup, left waiting for the write lock behind it.
func cleanupBehindAnotherLab(t *testing.T, b *ManagedTunnelBackend, k *routeKernel) (verified, cleaned <-chan error, resume func()) {
	t.Helper()

	reached, resume := k.pauseAt("-n " + routeOther)
	verified = k.goErr(func() error { return b.VerifyConfigured(k.ctx, routeOther) })
	await(t, reached, "the verification's pause")

	cleaned = k.goErr(func() error { return b.CleanupStage(k.ctx, routeLab) })
	waitFor(t, func() bool { return waitingCleanups(b.sealed.manager) != 0 }, "the cleanup's wait")
	requireStillWaiting(t, cleaned, "the cleanup")

	return verified, cleaned, resume
}

// A cleanup of the lab waits for its guard, held by a verification of the same route: meanwhile it
// neither faults the route, nor waits for the topology lock, nor changes the kernel. An early fault would
// also show as a race on the reads below.
func TestRouteCleanupWaitsForTheLabsVerification(t *testing.T) {
	b, k := connectedRoute(t)
	r := b.routes[routeLab]
	taken := guardTakenAt(b.sealed.manager, routeLab)
	reached, resume := k.pauseAt("-n " + routeHop + " -4 -json route get")

	verified := k.goErr(func() error { return b.VerifyConfigured(k.ctx, routeLab) })
	await(t, reached, "the verification's pause")

	cleaned := k.goErr(func() error { return b.CleanupStage(k.ctx, routeLab) })
	await(t, taken, "the cleanup's guard wait")

	k.mu.Lock()
	changes := len(k.commands)
	k.mu.Unlock()

	if r.entry.faulted || r.exit.faulted || waitingCleanups(b.sealed.manager) != 0 || changes != 0 {
		t.Fatal("the cleanup went on under the verification's guard")
	}

	resume()
	requireDone(t, map[string]<-chan error{"verify": verified, "cleanup": cleaned})

	k.gate = nil
	requireNoRoute(t, b, k)
}

// While the route's cleanup waits for the write lock behind another lab's guard, no new guard is given;
// the cleanup goes once that verification ends.
func TestRouteCleanupWaitsForAnotherLabsReader(t *testing.T) {
	b, k := routeBesideSingleHop(t)
	verified, cleaned, resume := cleanupBehindAnotherLab(t, b, k)

	if release, ok := b.sealed.manager.tryLockTrafficNamespace(routeLab); ok {
		release()
		t.Fatal("a guard was given while the cleanup waited")
	}

	resume()
	requireDone(t, map[string]<-chan error{"verify": verified, "cleanup": cleaned})
	requireRouteGoneBesideSingleHop(t, b, k)
}

// A preflight queued before the route's retirement sees the faulted route; one queued during it runs
// after it and passes.
func TestRoutePreflightAroundRetirement(t *testing.T) {
	t.Run("before", func(t *testing.T) {
		b, k := routeBesideSingleHop(t)
		verified, cleaned, resume := cleanupBehindAnotherLab(t, b, k)

		checked := k.goErr(func() error { return b.Preflight(k.ctx) })
		waitForQueuedWriter(t, b.sealed.manager)
		resume()

		if err := await(t, checked, "preflight"); !errors.Is(err, ErrRecoveryRequired) {
			t.Fatalf("preflight: %v", err)
		}

		requireDone(t, map[string]<-chan error{"verify": verified, "cleanup": cleaned})
		requireRouteGoneBesideSingleHop(t, b, k)
	})

	t.Run("during", func(t *testing.T) {
		b, k := routeBesideSingleHop(t)
		reached, resume := k.pauseAt(" link del ")

		cleaned := k.goErr(func() error { return b.CleanupStage(k.ctx, routeLab) })
		await(t, reached, "the removal's pause")

		checked := k.goErr(func() error { return b.Preflight(k.ctx) })
		requireStillWaiting(t, checked, "preflight")
		resume()

		requireDone(t, map[string]<-chan error{"cleanup": cleaned, "preflight": checked})
		requireRouteGoneBesideSingleHop(t, b, k)
	})
}

// A single-hop tunnel's cleanup retires its records under the read lock while the route's verification
// holds the lab's guard; the route is untouched.
func TestRouteVerifyBesideSingleHopCleanup(t *testing.T) {
	ctx := context.Background()
	b, k := routeBesideSingleHop(t)
	reached, resume := k.pauseAt("-n " + routeHop + " -4 -json route get")

	verified := k.goErr(func() error { return b.VerifyConfigured(k.ctx, routeLab) })
	await(t, reached, "the verification's pause")

	// It must not need the write lock, which the paused verification's read lock would hold off.
	if err := await(t, k.goErr(func() error { return b.CleanupStage(k.ctx, routeOther) }), "single-hop cleanup"); err != nil {
		t.Fatalf("single-hop cleanup: %v", err)
	}

	resume()
	requireDone(t, map[string]<-chan error{"verify": verified})

	k.gate = nil

	if b.tunnels[routeOther] != nil || b.VerifyConfigured(ctx, routeLab) != nil || b.Preflight(ctx) != nil {
		t.Fatal("the route or the records disagree after the single-hop cleanup")
	}
}
