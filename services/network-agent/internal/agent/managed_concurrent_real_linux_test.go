//go:build linux

package agent

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"
)

// testRealConcurrentWindows opens the real nftables traffic gates of A and B at the same time, then
// retires A while B's gate stays open. Part of TestManagedTunnelRegistryRealKernel. A gate lives
// trafficGateTTL (10 s): B's window must outlast A's close and cleanup.
func testRealConcurrentWindows(t *testing.T, parent context.Context, b *ManagedTunnelBackend, nsA, nsB string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(parent, 20*time.Second)

	var wg sync.WaitGroup

	defer func() {
		cancel()
		wg.Wait()
	}()

	manager := b.sealed.manager

	ipA := netip.MustParseAddr("192.0.2.10")
	ipB := netip.MustParseAddr("192.0.2.20")

	const uidA uint32 = 1001
	const uidB uint32 = 1002

	// Synthetic pins for the kernel policy only: no public address is verified.
	manager.mu.Lock()

	a, bb := b.tunnels[nsA], b.tunnels[nsB]
	a.expectedIPv4, bb.expectedIPv4 = ipA, ipB
	genA, genB := a.generation, bb.generation

	manager.mu.Unlock()

	// A wrong generation or sticky address opens no gate and leaves the tunnel alone.
	for _, test := range []struct {
		name       string
		generation string
		ip         netip.Addr
	}{
		{"foreign generation", genB, ipA},
		{"foreign IPv4", genA, ipB},
	} {
		err := b.WithTrafficWindow(ctx, nsA, test.generation, test.ip, uidA, time.Now().Add(time.Minute),
			func(context.Context) error {
				t.Error("invalid binding opened a gate")
				return nil
			})

		if !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("%s: %v", test.name, err)
		}
	}

	if err := b.VerifyConfigured(ctx, nsA); err != nil {
		t.Fatal(err)
	}

	type window struct {
		entered chan struct{}
		finish  chan struct{}
		done    chan error
	}

	start := func(ns, generation string, ip netip.Addr, uid, foreignUID uint32) *window {
		w := &window{entered: make(chan struct{}), finish: make(chan struct{}), done: make(chan error, 1)}

		checkGate := func(ctx context.Context) error {
			data, err := b.sealed.firewall.readProbeRulesetLocked(ctx, ns)
			if err != nil {
				return err
			}

			if _, err := verifyTrafficGatePolicy(data, uid, true); err != nil {
				return err
			}

			if _, err := verifyTrafficGatePolicy(data, foreignUID, true); err == nil {
				return errors.New("foreign UID policy accepted")
			}

			return nil
		}

		wg.Go(func() {
			w.done <- b.WithTrafficWindow(ctx, ns, generation, ip, uid, time.Now().Add(time.Minute),
				func(windowCtx context.Context) error {
					if err := checkGate(windowCtx); err != nil {
						return err
					}

					close(w.entered)

					select {
					case <-w.finish:
						// Again just before the close.
						return checkGate(windowCtx)
					case <-windowCtx.Done():
						return windowCtx.Err()
					}
				})
		})

		return w
	}

	opened := time.Now()
	wa := start(nsA, genA, ipA, uidA, uidB)
	wb := start(nsB, genB, ipB, uidB, uidA)

	for _, w := range []*window{wa, wb} {
		select {
		case <-w.entered:
		case err := <-w.done:
			t.Fatalf("window ended early: %v", err)
		case <-ctx.Done():
			t.Fatal("windows did not overlap")
		}
	}

	t.Logf("both gates open after %s", time.Since(opened))

	// Both real gates are open: a second window of the same namespace is refused.
	err := b.WithTrafficWindow(ctx, nsA, genA, ipA, uidA, time.Now().Add(time.Minute), func(context.Context) error {
		return errors.New("duplicate window entered")
	})
	if !errors.Is(err, ErrTrafficGateBusy) {
		t.Fatalf("duplicate window: %v", err)
	}

	if manager.mu.TryLock() {
		manager.mu.Unlock()
		t.Fatal("topology writer bypassed open gates")
	}

	// End A's window, keep B's gate open.
	close(wa.finish)

	select {
	case err := <-wa.done:
		if err != nil {
			t.Fatalf("close A: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("A did not finish")
	}

	cleanupDone := make(chan error, 1)
	started := time.Now()

	wg.Go(func() {
		cleanupCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()

		cleanupDone <- b.CleanupStage(cleanupCtx, nsA)
	})

	select {
	case err := <-cleanupDone:
		if err != nil {
			t.Fatalf("cleanup A beside B: %v", err)
		}
	case err := <-wb.done:
		t.Fatalf("B ended during A cleanup: %v", err)
	case <-ctx.Done():
		t.Fatal("cleanup did not complete")
	}

	t.Logf("A cleanup beside B's window: %s", time.Since(started))

	// B's gate is still valid after A's cleanup.
	close(wb.finish)

	select {
	case err := <-wb.done:
		if err != nil {
			t.Fatalf("B gate was affected: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("B did not finish")
	}

	t.Logf("B's window lasted %s", time.Since(opened))

	wg.Wait()

	if b.trackedTunnel(nsA) != nil || b.trackedTunnel(nsB) != bb {
		t.Fatal("incorrect tunnel retirement")
	}

	if err := b.sealed.Verify(ctx, nsA); err != nil {
		t.Fatalf("A was not sealed: %v", err)
	}

	if err := b.VerifyConfigured(ctx, nsB); err != nil {
		t.Fatalf("B configuration changed: %v", err)
	}

	if bb.generation != genB {
		t.Fatal("B generation changed")
	}
}

// testRealConcurrentCleanup retires A and B at the same time: both cleanups must reach their link
// deletion before either goes on. Every command still runs on the real kernel.
func testRealConcurrentCleanup(t *testing.T, parent context.Context, b *ManagedTunnelBackend, nsA, nsB string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(parent, 15*time.Second)

	manager := b.sealed.manager
	originalRun := manager.run

	entered := make(chan string, 2)
	proceed := make(chan struct{})
	results := make(chan error, 2)

	var wg sync.WaitGroup

	defer func() {
		cancel()
		wg.Wait()
		manager.run = originalRun
	}()

	// Holds each real link delete until both have arrived.
	manager.run = func(commandCtx context.Context, args ...string) ([]byte, error) {
		for _, ns := range []string{nsA, nsB} {
			if !slices.Equal(args, []string{"-n", ns, "link", "del", "dev", labWGInterface}) {
				continue
			}

			entered <- ns

			select {
			case <-proceed:
			case <-commandCtx.Done():
				return nil, commandCtx.Err()
			}

			break
		}

		return originalRun(commandCtx, args...)
	}

	for _, ns := range []string{nsA, nsB} {
		wg.Go(func() { results <- b.CleanupStage(ctx, ns) })
	}

	seen := make(map[string]bool)

	for range 2 {
		select {
		case ns := <-entered:
			seen[ns] = true
		case err := <-results:
			t.Fatalf("cleanup ended before overlap: %v", err)
		case <-ctx.Done():
			t.Fatal("cleanup operations serialized")
		}
	}

	if !seen[nsA] || !seen[nsB] {
		t.Fatal("both link removals did not overlap")
	}

	started := time.Now()

	close(proceed)

	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("concurrent cleanup timed out")
		}
	}

	wg.Wait()

	t.Logf("concurrent kernel retirement: %s", time.Since(started))

	for _, ns := range []string{nsA, nsB} {
		if b.trackedTunnel(ns) != nil {
			t.Fatalf("tunnel still tracked: %s", ns)
		}

		if err := b.sealed.Verify(ctx, ns); err != nil {
			t.Fatalf("namespace not sealed: %v", err)
		}
	}

	items, err := b.sealed.recovery.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}

	for _, item := range items {
		if item.Kind == "underlay_table" {
			t.Fatalf("underlay table remains: %s", item.Name)
		}
	}

	t.Log("concurrent kernel cleanup verified")
}
