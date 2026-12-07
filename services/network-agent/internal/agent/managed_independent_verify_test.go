package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func unexpectedProbeConfig(t *testing.T) *managedMultiProbeConfig {
	t.Helper()

	return &managedMultiProbeConfig{
		identPin: testManagedHTTPSources(t)[1].destination,
		run: func(context.Context, string, managedProbeHTTPSource) ([]byte, error) {
			return nil, errors.New("unexpected probe")
		},
	}
}

func TestManagedVerificationBesideTraffic(t *testing.T) {
	for _, mode := range []string{"generation", "configured", "sealed"} {
		t.Run(mode, func(t *testing.T) {
			f, gates := newConcurrentTrafficFixture(t)

			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)

			var wg sync.WaitGroup

			defer func() {
				cancel()
				wg.Wait()
			}()

			a, b := f.b.tunnels[registryNSA], f.b.tunnels[registryNSB]
			f.b.multiProbe = unexpectedProbeConfig(t)
			generationA := a.generation

			if mode == "sealed" {
				if err := f.b.CleanupStage(ctx, registryNSA); err != nil {
					t.Fatal(err)
				}
			}

			entered := make(chan struct{})
			finish := make(chan struct{})
			windowDone := make(chan error, 1)
			verified := make(chan error, 1)

			wg.Add(1)

			go func() {
				defer wg.Done()

				windowDone <- f.b.WithTrafficWindow(ctx, registryNSB, b.generation, b.expectedIPv4, trafficCaptureUID,
					time.Now().Add(time.Minute), func(windowCtx context.Context) error {
						close(entered)

						select {
						case <-finish:
							return nil
						case <-windowCtx.Done():
							return windowCtx.Err()
						}
					})
			}()

			select {
			case <-entered:
			case err := <-windowDone:
				t.Fatalf("B's window refused: %v", err)
			case <-ctx.Done():
				t.Fatal("B's window did not start")
			}

			wg.Add(1)

			go func() {
				defer wg.Done()

				switch mode {
				case "generation":
					generation, err := f.b.CurrentTunnelGeneration(context.Background(), registryNSA)
					if err == nil && generation != generationA {
						err = fmt.Errorf("unexpected generation: %s", generation)
					}

					verified <- err
				case "configured":
					verified <- f.b.VerifyConfigured(ctx, registryNSA)
				case "sealed":
					verified <- f.b.sealed.Verify(ctx, registryNSA)
				}
			}()

			select {
			case err := <-verified:
				if err != nil {
					t.Fatalf("A's verification failed: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("A's verification waited for B")
			}

			if !gates[registryNSB].open {
				t.Fatal("A's verification interrupted B")
			}

			close(finish)

			select {
			case err := <-windowDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("B's window did not finish")
			}

			wg.Wait()

			f.requireHealthy(t, registryNSB)

			if mode != "sealed" {
				f.requireHealthy(t, registryNSA)
			}
		})
	}
}

func TestManagedVerificationOwnGuard(t *testing.T) {
	f, _ := newConcurrentTrafficFixture(t)

	a := f.b.tunnels[registryNSA]
	manager := f.b.sealed.manager

	release, ok := manager.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("namespace guard refused")
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if err := f.b.VerifyConfigured(ctx, registryNSA); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("verification bypassed the guard: %v", err)
	}

	if err := f.b.sealed.Verify(ctx, registryNSA); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sealed verification bypassed the guard: %v", err)
	}

	if a.faulted || a.linkRemoved {
		t.Fatal("waiting for the guard faulted the tunnel")
	}

	release()

	if err := f.b.VerifyConfigured(context.Background(), registryNSA); err != nil {
		t.Fatalf("verification did not resume: %v", err)
	}
}

func TestManagedVerificationFaultIsolation(t *testing.T) {
	f := newRegistryFixture(t)
	f.connectBoth(t)

	ctx := context.Background()
	a, b := f.b.tunnels[registryNSA], f.b.tunnels[registryNSB]

	f.kernels[registryNSA].wrongMark = true

	if err := f.b.VerifyConfigured(ctx, registryNSA); err == nil {
		t.Fatal("a wrong fwmark verified")
	}

	if !a.faulted || a.linkRemoved {
		t.Fatal("incorrect fault transition")
	}

	if b.faulted || b.linkRemoved {
		t.Fatal("the fault reached B")
	}

	f.requireHealthy(t, registryNSB)

	release, ok := f.b.sealed.manager.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("the failed verification kept its guard")
	}

	release()

	if err := f.b.CleanupStage(ctx, registryNSA); err != nil {
		t.Fatal(err)
	}

	f.requireHealthy(t, registryNSB)
}

func TestManagedGenerationWaitsForOwnGuard(t *testing.T) {
	f, _ := newConcurrentTrafficFixture(t)
	f.b.multiProbe = unexpectedProbeConfig(t)

	a := f.b.tunnels[registryNSA]

	release, ok := f.b.sealed.manager.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("guard refused")
	}
	defer release()

	done := make(chan error, 1)

	go func() {
		_, err := f.b.CurrentTunnelGeneration(context.Background(), registryNSA)
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("the generation read bypassed the guard: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	a.faulted = true

	release()

	select {
	case err := <-done:
		if !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("a faulted generation reported: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the generation read stayed blocked")
	}

	f.requireHealthy(t, registryNSB)
}
