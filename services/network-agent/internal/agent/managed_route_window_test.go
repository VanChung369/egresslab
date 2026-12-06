package agent

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

// inLabWindow runs during, if set, inside the lab's open window, or fails.
func (k *routeKernel) inLabWindow(during func() error) error {
	k.mu.Lock()
	_, open := k.windows[routeLab]
	k.mu.Unlock()

	if !open {
		return errors.New("outside the lab's window")
	}

	if during == nil {
		return nil
	}

	return during()
}

func (k *routeKernel) busyHop() error {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.pids = map[string]string{routeHop: "4321\n"}

	return nil
}

// The single-source probe runs in the lab through both hops; its handshake is the older hop's, and a
// process left in the hop namespace after its window faults the route.
func TestRouteSingleSourceProbe(t *testing.T) {
	for name, busy := range map[string]bool{"clean": false, "hop busy after": true} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)
			want := k.setHandshake(routeHop, "", 100*time.Second)

			var during func() error
			if busy {
				during = k.busyHop
			}

			b.multiProbe = nil
			b.vpn.probe = func(_ context.Context, namespace, _ string) ([]byte, error) {
				if namespace != routeLab {
					return nil, errors.New("probe outside the lab")
				}

				return []byte("fl=1\nip=" + routeEgressIP + "\nts=1\n"), k.inLabWindow(during)
			}

			observation, err := b.ProbeConfigured(context.Background(), routeLab)
			if busy {
				requireProbeFaulted(t, b, k, err, ErrNetNSBusy)
				return
			}

			if err != nil || observation.HandshakeAt.Unix() != want || observation.IPv4.String() != routeEgressIP ||
				k.opened[routeLab] != 1 {
				t.Fatalf("probe: %+v %v", observation, err)
			}
		})
	}
}

// A traffic window on a route opens in the lab only, and only with the hop namespace idle before it;
// a process found there after it refuses the window's result.
func TestRouteTrafficWindow(t *testing.T) {
	for name, c := range map[string]struct{ before, after bool }{
		"clean":       {},
		"busy before": {before: true},
		"busy after":  {after: true},
	} {
		t.Run(name, func(t *testing.T) {
			b, k := connectedRoute(t)
			r := b.routes[routeLab]
			r.exit.expectedIPv4 = netip.MustParseAddr(routeEgressIP)

			var during func() error
			if c.after {
				during = k.busyHop
			}

			if c.before {
				_ = k.busyHop()
			}

			runs := 0
			err := b.WithTrafficWindow(context.Background(), routeLab, r.exit.generation, r.exit.expectedIPv4,
				trafficCaptureUID, time.Now().Add(time.Minute), func(context.Context) error {
					runs++
					return k.inLabWindow(during)
				})

			busy := c.before || c.after
			if busy != errors.Is(err, ErrNetNSBusy) || !busy && err != nil || (runs == 1) == c.before ||
				k.opened[routeLab] != runs || len(k.windows) != 0 {
				t.Fatalf("window: %v, runs %d", err, runs)
			}
		})
	}
}
