//go:build linux

package agent

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"
)

func testMixedRouteKernelLoad(t *testing.T, ctx context.Context, b *ManagedTunnelBackend, routeLab, entryStage, exitStage string) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
	}()

	peer := routeKernelPeer{link: "test-single", address: "203.0.113.7", port: "51822", clientCIDR: "10.4.0.2/32",
		clientKey: 6, serverKey: 7, clientMTU: "MTU = 1280\n"}
	configureRouteKernelPeer(t, ctx, b, peer)
	config := routeKernelClientConfig(t, ctx, b, peer)
	defer clear(config)
	stage, err := b.vault.StageManagedConfig(vaultProfileB, config)
	if err != nil {
		t.Fatal(err)
	}

	singleLab, err := b.sealed.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err := b.CleanupStage(cleanupCtx, singleLab); err != nil {
			t.Error(err)
			return
		}
		if err := b.sealed.Delete(cleanupCtx, singleLab); err != nil {
			t.Error(err)
		}
	})
	if err := b.sealed.Seal(ctx, singleLab); err != nil {
		t.Fatal(err)
	}
	if err := b.ConnectStage(ctx, vaultProfileB, singleLab, stage.StageID); err != nil {
		t.Fatal(err)
	}

	pin := netip.MustParseAddr("192.0.2.20")
	m := b.sealed.manager
	m.mu.Lock()
	b.tunnels[singleLab].expectedIPv4 = pin
	genSingle := b.tunnels[singleLab].generation
	genRoute, routePin := b.tunnels[routeLab].generation, b.tunnels[routeLab].expectedIPv4
	m.mu.Unlock()

	window := func(lab, generation string, pin netip.Addr, uid uint32, run func(context.Context) error) error {
		bounded, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		return b.WithTrafficWindow(bounded, lab, generation, pin, uid, time.Now().Add(time.Minute), run)
	}

	const samples = 50
	var routeTimes, singleTimes [samples]time.Duration
	for i := range samples {
		results := make(chan error, 2)
		run := func(context.Context) error { return nil }
		workers.Go(func() {
			started := time.Now()
			err := window(routeLab, genRoute, routePin, 1001, run)
			routeTimes[i] = time.Since(started)
			results <- err
		})
		workers.Go(func() {
			started := time.Now()
			err := window(singleLab, genSingle, pin, 1002, run)
			singleTimes[i] = time.Since(started)
			results <- err
		})
		for range 2 {
			if err := await(t, results, "mixed traffic window"); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, sample := range []struct {
		name  string
		times []time.Duration
	}{{"single-hop", singleTimes[:]}, {"double-hop", routeTimes[:]}} {
		slices.Sort(sample.times)
		percentile := func(p int) time.Duration { return sample.times[(p*samples+99)/100-1] }
		t.Logf("%s windows, n=%d: p50=%s p95=%s p99=%s", sample.name, samples, percentile(50), percentile(95), percentile(99))
	}

	open, finish := make(chan struct{}), make(chan struct{})
	windowDone, cleanupDone := make(chan error, 1), make(chan error, 1)
	workers.Go(func() {
		windowDone <- window(singleLab, genSingle, pin, 1002, func(windowCtx context.Context) error {
			close(open)
			select {
			case <-finish:
				return nil
			case <-windowCtx.Done():
				return windowCtx.Err()
			}
		})
	})
	await(t, open, "single-hop gate")
	started := time.Now()
	workers.Go(func() { cleanupDone <- b.CleanupStage(ctx, routeLab) })
	waitFor(t, func() bool { return waitingCleanups(m) != 0 }, "double-hop cleanup wait")
	if release, ok := m.tryLockTrafficNamespace(routeLab); ok {
		release()
		t.Fatal("a new guard bypassed the waiting route cleanup")
	}
	close(finish)
	requireDone(t, map[string]<-chan error{"single-hop close": windowDone, "double-hop cleanup": cleanupDone})
	t.Logf("double-hop cleanup queued behind a single-hop window: %s", time.Since(started))
	if err := b.VerifyConfigured(ctx, singleLab); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	if err := b.ConnectRouteStage(ctx, vaultProfileA, routeLab, entryStage, exitStage); err != nil {
		t.Fatal(err)
	}
	if tnl := b.trackedTunnel(routeLab); tnl == nil || tnl.generation == genRoute {
		t.Fatal("rebuilding both hops must establish a fresh route generation")
	}
	requireRouteKernelHandshake(t, ctx, b, routeLab)
	t.Logf("local two-hop rebuild through both handshakes: %s", time.Since(started))
}
