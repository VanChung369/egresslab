package agent

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

const routeEgressIP = "8.8.4.4"

// routeMultiProbe gives b a multi-source probe whose worker answers routeEgressIP inside the lab's own
// window; during, when set, runs in the worker for each source, by index. It returns the sources asked.
func routeMultiProbe(t *testing.T, b *ManagedTunnelBackend, k *routeKernel, during func(int) error) *[]string {
	t.Helper()

	sources := testManagedHTTPSources(t)
	asked := &[]string{}

	// Keep synthetic handshake timestamps on the same clock as the source observations.
	base := time.Unix(1795500000, 0).UTC()
	k.mu.Lock()
	k.handshakeBase = base
	k.mu.Unlock()
	k.setHandshake(routeHop, "", 0)
	k.setHandshake(routeLab, "", 0)

	b.multiProbe = &managedMultiProbeConfig{
		identPin: sources[1].destination,
		clock:    offsetClock(base, time.Millisecond),
		run: func(_ context.Context, namespace string, source managedProbeHTTPSource) ([]byte, error) {
			k.mu.Lock()
			_, open := k.windows[routeLab]
			k.mu.Unlock()

			if namespace != routeLab || !open {
				return nil, errors.New("worker outside the lab's window")
			}

			*asked = append(*asked, source.id)

			if during != nil {
				if err := during(len(*asked) - 1); err != nil {
					return nil, err
				}
			}

			return syntheticSourceBody(source, routeEgressIP), nil
		},
	}

	return asked
}

// probeRouteExit probes a route's exit through the path its monitor and its combined probe share.
func probeRouteExit(ctx context.Context, b *ManagedTunnelBackend) (ManagedMultiProbeObservation, error) {
	release, err := b.sealed.manager.lockProbeNamespace(ctx, routeLab)
	if err != nil {
		return ManagedMultiProbeObservation{}, err
	}
	defer release()

	return b.probeConfiguredMultiLocked(ctx, routeLab, "", nil, nil, nil)
}

// setHandshake makes ns's wg0 report a handshake ago old for peer, the hop's own when empty, and
// returns its time.
func (k *routeKernel) setHandshake(ns, peer string, ago time.Duration) int64 {
	k.mu.Lock()
	defer k.mu.Unlock()

	if peer == "" {
		peer = k.wg[ns].peer
	}

	now := k.handshakeBase
	if now.IsZero() {
		now = time.Now()
	}
	at := now.Add(-ago).Unix()
	k.wg[ns].handshake = fmt.Sprintf("%s\t%d", peer, at)

	return at
}

// The probe runs in the lab through both hops: it pins the exit address, and its handshake is the older
// hop's, whichever hop that is.
func TestRouteMultiProbe(t *testing.T) {
	for name, older := range map[string]string{"entry older": routeHop, "exit older": routeLab} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)
			asked := routeMultiProbe(t, b, k, nil)
			want := k.setHandshake(older, "", 100*time.Second)

			observation, err := probeRouteExit(context.Background(), b)
			if err != nil || observation.HandshakeAt.Unix() != want {
				t.Fatalf("handshake %v, not the older hop's: %v", observation.HandshakeAt, err)
			}

			if r := b.routes[routeLab]; len(*asked) != 2 || k.opened[routeLab] != 2 || len(k.opened) != 1 ||
				len(k.windows) != 0 || r.exit.unusable() ||
				r.exit.expectedIPv4.String() != routeEgressIP || observation.TunnelGeneration != r.exit.generation {
				t.Fatalf("probe: %+v, asked %v", observation, *asked)
			}
		})
	}
}

// requireProbeFaulted: the probe failed with want (when set), its windows closed, and the route is faulted
// with its removal left to CleanupStage, which then removes it.
func requireProbeFaulted(t *testing.T, b *ManagedTunnelBackend, k *routeKernel, err, want error) {
	t.Helper()

	if want != nil && !errors.Is(err, want) || !errors.Is(err, ErrManagedProbeFailed) ||
		!errors.Is(err, errRouteCleanupDeferred) || !b.routes[routeLab].exit.unusable() || len(k.windows) != 0 {
		t.Fatalf("probe: %v", err)
	}

	k.pids, k.pidsFail = nil, ""

	if err := b.CleanupStage(context.Background(), routeLab); err != nil {
		t.Fatal(err)
	}

	requireNoRoute(t, b, k)
}

// Either hop's handshake must be recent and the hop's own, and neither may postdate the finish. A
// failure keeps the pin of the generation it faults.
func TestRouteProbeRefusesAHopHandshake(t *testing.T) {
	for name, set := range map[string]func(*routeKernel){
		"entry stale":   func(k *routeKernel) { k.setHandshake(routeHop, "", maxManagedHandshakeAge+time.Second) },
		"entry ahead":   func(k *routeKernel) { k.setHandshake(routeHop, "", -time.Minute) },
		"entry foreign": func(k *routeKernel) { k.setHandshake(routeHop, k.wg[routeLab].peer, 0) },
		"exit ahead":    func(k *routeKernel) { k.setHandshake(routeLab, "", -time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)
			routeMultiProbe(t, b, k, nil)

			if _, err := probeRouteExit(context.Background(), b); err != nil {
				t.Fatal(err)
			}

			set(k)

			_, err := probeRouteExit(context.Background(), b)
			if b.routes[routeLab].exit.expectedIPv4.String() != routeEgressIP {
				t.Fatal("the pin changed")
			}

			requireProbeFaulted(t, b, k, err, ErrManagedHandshake)
		})
	}
}

// The hop namespace holds no process and keeps its firewall around every window: a change found before
// the first, between them or after the last faults the route, and no later window opens.
func TestRouteProbeRefusesABusyOrDriftedHop(t *testing.T) {
	busy := func(k *routeKernel) { k.pids = map[string]string{routeHop: "4321\n"} }

	for name, c := range map[string]struct {
		at    int // the source during which change runs; -1 before the probe
		asked int
		set   func(*routeKernel)
		want  error
	}{
		"busy before":          {-1, 0, busy, ErrNetNSBusy},
		"busy between":         {0, 1, busy, ErrNetNSBusy},
		"busy after":           {1, 2, busy, ErrNetNSBusy},
		"unreadable between":   {0, 1, func(k *routeKernel) { k.pidsFail = routeHop }, errInjectedPids},
		"permits gone between": {0, 1, func(k *routeKernel) { k.rulesets[routeHop] = sealedRulesetFixture(k.t) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)
			change := func(index int) error {
				if index == c.at {
					k.mu.Lock()
					c.set(k)
					k.mu.Unlock()
				}

				return nil
			}
			asked := routeMultiProbe(t, b, k, change)
			_ = change(-1)

			_, err := probeRouteExit(context.Background(), b)
			if len(*asked) != c.asked || k.opened[routeLab] != c.asked {
				t.Fatalf("asked %v in %d windows", *asked, k.opened[routeLab])
			}

			requireProbeFaulted(t, b, k, err, c.want)
		})
	}
}

// A source with no answer leaves the route as it is once its window closed with both namespaces idle
// and the route verified; a process in the hop namespace then faults it.
func TestRouteProbeNoAnswer(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		b, k := connectedRoute(t)
		routeMultiProbe(t, b, k, func(int) error { return ErrManagedProbeNoAnswer })

		_, err := probeRouteExit(context.Background(), b)
		if !errors.Is(err, ErrManagedProbeSourceUnavailable) || b.routes[routeLab].exit.unusable() || len(k.windows) != 0 {
			t.Fatalf("probe: %v", err)
		}
	})

	t.Run("hop busy", func(t *testing.T) {
		b, k := connectedRoute(t)
		routeMultiProbe(t, b, k, func(int) error {
			k.mu.Lock()
			k.pids = map[string]string{routeHop: "4321\n"}
			k.mu.Unlock()

			return ErrManagedProbeNoAnswer
		})

		_, err := probeRouteExit(context.Background(), b)
		requireProbeFaulted(t, b, k, err, ErrNetNSBusy)
	})
}

// A clock step at the finish leaves no age to judge: both hops' handshakes must still name their peer
// in the expected format, or the route faults.
func TestRouteProbeClockStepAtTheFinish(t *testing.T) {
	for name, malformed := range map[string]bool{"well formed": false, "entry malformed": true} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)
			routeMultiProbe(t, b, k, nil)
			b.multiProbe.clock = offsetClock(k.handshakeBase, time.Second, 0, 0, 0, time.Hour)

			if malformed {
				k.wg[routeHop].handshake = k.wg[routeHop].peer + " 1"
			}

			_, err := probeRouteExit(context.Background(), b)
			if malformed {
				requireProbeFaulted(t, b, k, err, ErrManagedHandshake)
				return
			}

			if !errors.Is(err, ErrManagedProbeSourceUnavailable) || b.routes[routeLab].exit.unusable() {
				t.Fatalf("probe: %v", err)
			}
		})
	}
}

// The single-hop probe operations refuse a route's lab before any window and leave the route as it is: a
// route is probed through its own operations.
func TestAgentLevelProbesRefuseARoute(t *testing.T) {
	ctx := context.Background()

	for name, probe := range map[string]func(*ManagedTunnelBackend) error{
		"single source": func(b *ManagedTunnelBackend) error {
			b.multiProbe = nil
			b.vpn.probe = func(context.Context, string, string) ([]byte, error) {
				return []byte("fl=1\nip=" + routeEgressIP + "\nts=1\n"), nil
			}

			_, err := b.ProbeConfigured(ctx, routeLab)

			return err
		},
		"multi source": func(b *ManagedTunnelBackend) error {
			_, err := b.ProbeConfiguredMulti(ctx, routeLab)
			return err
		},
		"for generation": func(b *ManagedTunnelBackend) error {
			_, err := b.ProbeConfiguredMultiForGeneration(ctx, routeLab, b.routes[routeLab].generation)
			return err
		},
		"with overlay": func(b *ManagedTunnelBackend) error {
			_, err := b.ProbeConfiguredMultiForGenerationWithOverlay(ctx, routeLab, b.routes[routeLab].generation,
				MonitorTrafficOverlay{})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)
			asked := routeMultiProbe(t, b, k, nil)

			err := probe(b)
			if r := b.routes[routeLab]; !errors.Is(err, errRouteTunnel) || errors.Is(err, ErrManagedProbeFailed) || len(*asked) != 0 ||
				len(k.opened) != 0 || r.exit.unusable() || r.entry.unusable() {
				t.Fatalf("route probed as a single hop: %v, asked %v", err, *asked)
			}
		})
	}
}

// An exit handshake with no packet through the hop permit did not cross the entry: the probe faults the
// route.
func TestRouteProbeRequiresTheExitThroughTheEntry(t *testing.T) {
	b, k := connectedRoute(t)
	routeMultiProbe(t, b, k, nil)

	k.mu.Lock()
	k.crossed = 0
	k.mu.Unlock()

	_, err := probeRouteExit(context.Background(), b)
	requireProbeFaulted(t, b, k, err, ErrManagedHandshake)
}
