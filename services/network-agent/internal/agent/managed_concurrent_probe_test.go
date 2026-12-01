package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"
)

// Probed namespaces get a probe kernel accepting any source's window; the others their gate kernel.
func concurrentProbeFirewall(t *testing.T, f *registryFixture, windows map[string]*probeWindowKernel,
	gates map[string]*trafficGateKernel) {
	t.Helper()

	type policy struct {
		destination netip.Addr
		capture     []byte
	}

	policies := make(map[string]policy)

	for _, source := range testManagedHTTPSources(t) {
		script, err := managedProbeRulesFor(source.destination)
		if err != nil {
			t.Fatal(err)
		}

		policies[script] = policy{destination: source.destination, capture: probeCaptureForDestination(t, source.destination)}
	}

	firewall := f.b.sealed.firewall

	firewall.list = func(ctx context.Context, ns string) ([]byte, error) {
		if window, ok := windows[ns]; ok {
			return window.list(ctx, ns)
		}

		return gates[ns].list(ctx, ns)
	}

	firewall.run = func(ctx context.Context, ns, script string, checkOnly bool) error {
		window, ok := windows[ns]
		if !ok {
			return gates[ns].run(ctx, ns, script, checkOnly)
		}

		if p, ok := policies[script]; ok {
			if window.open {
				t.Error("overlapping probe window")
			}

			window.expectedScript, window.destination, window.window = script, p.destination, p.capture
		}

		return window.run(ctx, ns, script, checkOnly)
	}
}

func newConcurrentProbeFixture(t *testing.T, probed ...string) (*registryFixture, map[string]*probeWindowKernel,
	map[string]*trafficGateKernel) {
	t.Helper()

	f, gates := newConcurrentTrafficFixture(t)
	sources := testManagedHTTPSources(t)

	windows := make(map[string]*probeWindowKernel)

	for _, ns := range probed {
		windows[ns] = &probeWindowKernel{t: t, sealed: encodeRuleset(t, sealedRulesetFixture(t))}
		f.b.tunnels[ns].expectedIPv4 = netip.Addr{}
		f.kernels[ns].wgOverrides["latest-handshakes"] = fmt.Sprintf("%s\t%d", demoKey(2), time.Now().Unix())
	}

	concurrentProbeFirewall(t, f, windows, gates)

	// Wall time from the monotonic clock: a host stepping the VM's clock must not decide a test.
	base := time.Now()
	f.b.multiProbe = &managedMultiProbeConfig{identPin: sources[1].destination, clock: func() (time.Time, time.Duration) {
		elapsed := time.Since(base)
		return base.Add(elapsed), elapsed
	}}

	return f, windows, gates
}

func TestManagedConcurrentProbes(t *testing.T) {
	for _, mode := range []string{"healthy", "A fails", "both fail"} {
		t.Run(mode, func(t *testing.T) {
			f, windows, _ := newConcurrentProbeFixture(t, registryNSA, registryNSB)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)

			var wg sync.WaitGroup

			defer func() {
				cancel()
				wg.Wait()
			}()

			entered := make(chan string, 2)
			finish := make(chan struct{})
			ips := map[string]string{registryNSA: "8.8.4.4", registryNSB: "8.8.8.8"}
			probeFailure := errors.New("synthetic probe failure")
			fails := func(ns string) bool { return mode == "both fail" || mode == "A fails" && ns == registryNSA }

			f.b.multiProbe.run = func(probeCtx context.Context, ns string, source managedProbeHTTPSource) ([]byte, error) {
				if source.id == managedCloudflareSourceID {
					entered <- ns

					select {
					case <-finish:
					case <-probeCtx.Done():
						return nil, probeCtx.Err()
					}

					if fails(ns) {
						return nil, probeFailure
					}
				}

				return syntheticSourceBody(source, ips[ns]), nil
			}

			type result struct {
				namespace   string
				observation ManagedMultiProbeObservation
				err         error
			}

			results := make(chan result, 2)

			for _, ns := range []string{registryNSA, registryNSB} {
				generation := f.b.tunnels[ns].generation

				wg.Add(1)

				go func(namespace, generation string) {
					defer wg.Done()

					observation, err := f.b.ProbeConfiguredMultiForGeneration(ctx, namespace, generation)
					results <- result{namespace: namespace, observation: observation, err: err}
				}(ns, generation)
			}

			seen := make(map[string]bool)

			for range 2 {
				select {
				case ns := <-entered:
					seen[ns] = true
				case res := <-results:
					t.Fatalf("a probe ended before the overlap: %v", res.err)
				case <-ctx.Done():
					t.Fatal("the probes did not overlap")
				}
			}

			if !seen[registryNSA] || !seen[registryNSB] || !windows[registryNSA].open || !windows[registryNSB].open {
				t.Fatal("both probe gates were not open")
			}

			a := f.b.tunnels[registryNSA]

			err := f.b.WithTrafficWindow(ctx, registryNSA, a.generation, netip.MustParseAddr(ips[registryNSA]),
				trafficCaptureUID, time.Now().Add(time.Minute), func(context.Context) error {
					t.Error("traffic overlapped its own namespace's probe")
					return nil
				})
			if !errors.Is(err, ErrTrafficGateBusy) {
				t.Fatalf("its own probe did not hold traffic back: %v", err)
			}

			close(finish)

			for range 2 {
				select {
				case res := <-results:
					if fails(res.namespace) {
						if !errors.Is(res.err, ErrManagedProbeFailed) {
							t.Errorf("%s: probe failure lost: %v", res.namespace, res.err)
						}

						continue
					}

					if res.err != nil || res.observation.IPv4 != netip.MustParseAddr(ips[res.namespace]) {
						t.Errorf("%s: a valid probe failed: %v", res.namespace, res.err)
					}
				case <-ctx.Done():
					t.Fatal("concurrent probe cleanup deadlocked")
				}
			}

			wg.Wait()

			for _, ns := range []string{registryNSA, registryNSB} {
				if windows[ns].open {
					t.Fatalf("%s: probe gate left open", ns)
				}

				if fails(ns) {
					if f.b.tunnels[ns] != nil {
						t.Fatalf("%s: failed tunnel kept", ns)
					}

					continue
				}

				f.requireHealthy(t, ns)

				if f.b.tunnels[ns].expectedIPv4 != netip.MustParseAddr(ips[ns]) {
					t.Fatalf("%s: wrong sticky address", ns)
				}
			}
		})
	}
}

func TestManagedProbeBesideTrafficWindow(t *testing.T) {
	for _, single := range []bool{false, true} {
		t.Run(fmt.Sprint("single source: ", single), func(t *testing.T) {
			f, windows, gates := newConcurrentProbeFixture(t, registryNSA)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			entered := make(chan struct{}, 1)
			finish := make(chan struct{})

			hold := func(probeCtx context.Context) error {
				entered <- struct{}{}

				select {
				case <-finish:
					return nil
				case <-probeCtx.Done():
					return probeCtx.Err()
				}
			}

			probed := make(chan error, 1)

			if single {
				f.b.multiProbe = nil
				f.b.vpn.probe = func(probeCtx context.Context, _, _ string) ([]byte, error) {
					return []byte("fl=1\nip=8.8.4.4\nts=1\n"), hold(probeCtx)
				}

				go func() {
					_, err := f.b.ProbeConfigured(ctx, registryNSA)
					probed <- err
				}()
			} else {
				f.b.multiProbe.run = func(probeCtx context.Context, _ string, source managedProbeHTTPSource) ([]byte, error) {
					if source.id == managedCloudflareSourceID {
						if err := hold(probeCtx); err != nil {
							return nil, err
						}
					}

					return syntheticSourceBody(source, "8.8.4.4"), nil
				}

				go func() {
					_, err := f.b.ProbeConfiguredMultiForGeneration(ctx, registryNSA, f.b.tunnels[registryNSA].generation)
					probed <- err
				}()
			}

			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("A's probe never started")
			}

			b := f.b.tunnels[registryNSB]
			overlapped := false

			err := f.b.WithTrafficWindow(ctx, registryNSB, b.generation, b.expectedIPv4, trafficCaptureUID,
				time.Now().Add(time.Minute), func(context.Context) error {
					overlapped = windows[registryNSA].open && gates[registryNSB].open
					return nil
				})
			if err != nil || !overlapped {
				t.Fatalf("B's window beside A's probe: overlapped %v: %v", overlapped, err)
			}

			close(finish)

			if err := <-probed; err != nil {
				t.Fatal(err)
			}

			f.requireHealthy(t, registryNSA)
			f.requireHealthy(t, registryNSB)

			if gates[registryNSB].open || gates[registryNSB].opened != 1 || windows[registryNSA].open {
				t.Fatal("a gate was left open")
			}
		})
	}
}

func TestManagedProbeCleanupRejectsReplacement(t *testing.T) {
	f := newRegistryFixture(t)

	if err := f.connect(t, registryNSA, registryLinkA); err != nil {
		t.Fatal(err)
	}

	old := f.b.tunnels[registryNSA]
	old.faulted = true

	if err := f.b.Disconnect(context.Background(), registryNSA); err != nil {
		t.Fatal(err)
	}

	cleanup := func(attempt *managedTunnel) error {
		release, ok := f.b.sealed.manager.tryLockTrafficNamespace(registryNSA)
		if !ok {
			t.Fatal("namespace guard refused")
		}
		defer release()

		return f.b.cleanupFailedProbe(attempt)
	}

	if err := cleanup(old); err != nil {
		t.Fatalf("cleanup of a tunnel already removed: %v", err)
	}

	if err := f.connect(t, registryNSA, registryLinkB); err != nil {
		t.Fatal(err)
	}

	current := f.b.tunnels[registryNSA]
	if old == current || old.generation == current.generation {
		t.Fatal("invalid replacement fixture")
	}

	if err := cleanup(nil); !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("cleanup without an attempt was accepted: %v", err)
	}

	if err := cleanup(current); !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("cleanup of a healthy tunnel was accepted: %v", err)
	}

	for _, faulted := range []bool{false, true} {
		current.faulted = faulted

		if err := cleanup(old); !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("a stale cleanup was accepted (replacement faulted: %v): %v", faulted, err)
		}

		if f.b.tunnels[registryNSA] != current {
			t.Fatal("a stale cleanup removed the replacement")
		}
	}

	current.faulted = false
	f.requireHealthy(t, registryNSA)
}
