package agent

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

func newConcurrentTrafficFixture(t *testing.T) (*registryFixture, map[string]*trafficGateKernel) {
	t.Helper()

	f := newRegistryFixture(t)
	f.connectBoth(t)

	sealed := encodeRuleset(t, sealedRulesetFixture(t))
	active := probeCapture(t, "nft-lab-traffic-active.json")

	gates := make(map[string]*trafficGateKernel)
	for _, ns := range []string{registryNSA, registryNSB} {
		gates[ns] = &trafficGateKernel{t: t, sealed: sealed, gate: active}
	}

	f.b.tunnels[registryNSA].expectedIPv4 = netip.MustParseAddr("8.8.4.4")
	f.b.tunnels[registryNSB].expectedIPv4 = netip.MustParseAddr("9.9.9.9")

	firewall := f.b.sealed.firewall
	firewall.list = func(ctx context.Context, ns string) ([]byte, error) { return gates[ns].list(ctx, ns) }
	firewall.run = func(ctx context.Context, ns, script string, checkOnly bool) error {
		return gates[ns].run(ctx, ns, script, checkOnly)
	}

	// No process in either lab namespace.
	manager := f.b.sealed.manager
	runIP := manager.run
	manager.run = func(ctx context.Context, args ...string) ([]byte, error) {
		if len(args) == 3 && args[0] == "netns" && args[1] == "pids" {
			if _, exists := gates[args[2]]; exists {
				return nil, nil
			}
		}

		return runIP(ctx, args...)
	}

	return f, gates
}

// Two namespaces hold their windows open at the same time; a second window of one is refused, and a
// topology writer waits for both.
func TestManagedConcurrentTrafficWindows(t *testing.T) {
	f, gates := newConcurrentTrafficFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	entered := make(chan string, 2)
	results := make(chan error, 2)
	finish := make(chan struct{})

	open := func(ns string) error {
		tunnel := f.b.tunnels[ns]

		return f.b.WithTrafficWindow(ctx, ns, tunnel.generation, tunnel.expectedIPv4, trafficCaptureUID,
			time.Now().Add(time.Minute), func(windowCtx context.Context) error {
				entered <- ns

				select {
				case <-finish:
					return nil
				case <-windowCtx.Done():
					return windowCtx.Err()
				}
			})
	}

	for _, ns := range []string{registryNSA, registryNSB} {
		go func(namespace string) { results <- open(namespace) }(ns)
	}

	seen := make(map[string]bool)

	for range 2 {
		select {
		case ns := <-entered:
			seen[ns] = true
		case err := <-results:
			t.Fatalf("a window ended too early: %v", err)
		case <-ctx.Done():
			t.Fatal("the windows did not overlap")
		}
	}

	if !seen[registryNSA] || !seen[registryNSB] {
		t.Fatal("one namespace never entered")
	}

	if !gates[registryNSA].open || !gates[registryNSB].open {
		t.Fatal("the gates were not open at the same time")
	}

	a := f.b.tunnels[registryNSA]

	err := f.b.WithTrafficWindow(ctx, registryNSA, a.generation, a.expectedIPv4, trafficCaptureUID,
		time.Now().Add(time.Minute), func(context.Context) error {
			t.Error("a second window opened on A")
			return nil
		})
	if !errors.Is(err, ErrTrafficGateBusy) {
		t.Fatalf("duplicate window: %v", err)
	}

	manager := f.b.sealed.manager

	if manager.mu.TryLock() {
		manager.mu.Unlock()
		t.Fatal("a topology writer bypassed the open gates")
	}

	close(finish)

	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("a window did not finish")
		}
	}

	for _, ns := range []string{registryNSA, registryNSB} {
		if gates[ns].open || gates[ns].opened != 1 {
			t.Fatalf("%s: incorrect gate lifecycle", ns)
		}

		if f.b.sealed.firewall.isDrifted(ns) {
			t.Fatalf("%s: a healthy window marked the namespace drifted", ns)
		}

		f.requireHealthy(t, ns)
	}
}

// Both windows fail to confirm their close at the same time: each namespace is marked drifted, and the
// drift state takes concurrent writers.
func TestManagedConcurrentTrafficWindowsDrift(t *testing.T) {
	f, gates := newConcurrentTrafficFixture(t)

	for _, gate := range gates {
		gate.failDel = true
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	start := make(chan struct{})
	results := make(chan error, 2)

	for _, ns := range []string{registryNSA, registryNSB} {
		go func(namespace string) {
			tunnel := f.b.tunnels[namespace]
			<-start

			results <- f.b.WithTrafficWindow(ctx, namespace, tunnel.generation, tunnel.expectedIPv4, trafficCaptureUID,
				time.Now().Add(time.Minute), func(context.Context) error { return nil })
		}(ns)
	}

	close(start)

	for range 2 {
		if err := <-results; !errors.Is(err, ErrTrafficGate) {
			t.Fatalf("an unconfirmed close was accepted: %v", err)
		}
	}

	for _, ns := range []string{registryNSA, registryNSB} {
		if !f.b.sealed.firewall.isDrifted(ns) {
			t.Fatalf("%s was not marked drifted", ns)
		}
	}
}
