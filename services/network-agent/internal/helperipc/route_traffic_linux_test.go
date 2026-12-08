//go:build linux

package helperipc

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func unexpectedRouteTrafficMonitor(t *testing.T) RouteMonitorTunnelBackend {
	t.Helper()
	return routeMonitorTestBackend(func(context.Context, string, string, netip.Addr, *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		t.Error("unexpected monitor call")
		return MultiProbeObservation{}, errLabInvalid
	})
}

func newRouteTrafficWindowFixture(t *testing.T, enabled bool, monitor RouteMonitorTunnelBackend) (
	*tunnelFixture, *fakeTrafficWindowBackend, Request, PreparedLeaseInfo,
) {
	t.Helper()
	f, backend, req := newPreparedRouteMonitorFixture(t, monitor)
	lease := f.labs.tunnelStates.current().preparedLease.info
	windows := &fakeTrafficWindowBackend{fakeGenerationProbeBackend: backend.fakeGenerationProbeBackend, expectedIPv4: lease.IPv4}
	// Provision the test fixture before starting any request or keeper.
	f.labs.generationProbes = windows
	f.labs.routeApplicationTraffic = enabled
	return f, windows, req, lease
}

func newRouteProxyFixture(t *testing.T) *proxyFixture {
	t.Helper()
	f, windows, prep, lease := newRouteTrafficWindowFixture(t, true, unexpectedRouteTrafficMonitor(t))
	return serveProxyFixture(t, f, windows, prep, lease, true)
}

func TestRouteApplicationTrafficWindow(t *testing.T) {
	for _, tt := range []struct {
		name    string
		enabled bool
	}{
		{"monitor only", false},
		{"traffic provisioned", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, windows, _, lease := newRouteTrafficWindowFixture(t, tt.enabled, unexpectedRouteTrafficMonitor(t))
			called := false
			err := f.labs.WithPreparedTrafficWindow(t.Context(), lease.ReservationID, 1001, func(context.Context) error {
				called = true
				return nil
			})
			if tt.enabled {
				if err != nil || !called || windows.opened != 1 {
					t.Fatalf("provisioned window: %v, called %v, windows %d", err, called, windows.opened)
				}
			} else if !errors.Is(err, errLabUnavailable) || called || windows.opened != 0 {
				t.Fatalf("monitor-only window: %v, called %v, windows %d", err, called, windows.opened)
			}
		})
	}
}

func TestRouteApplicationTrafficInterface(t *testing.T) {
	requireUnprivileged(t)
	for _, tt := range []struct {
		name      string
		provision bool
		dial      bool
		level     int
	}{
		{"monitor only", false, true, RouteMonitorInterface},
		{"no proxy dialer", true, false, RouteMonitorInterface},
		{"fully provisioned", true, true, RouteTrafficInterface},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, probe := newGenerationProbeFixture(t)
			backend := &fakeTrafficWindowBackend{fakeGenerationProbeBackend: probe}
			route, monitor := routeProbeTestBackend(nil), unexpectedRouteTrafficMonitor(t)
			if _, err := NewRouteTrafficLifecycleWithSlots(f.backend, probe, route, monitor, 2); !errors.Is(err, errLabUnavailable) {
				t.Fatalf("accepted a backend without a traffic gate: %v", err)
			}
			constructor := NewRouteMonitorLifecycleWithSlots
			if tt.provision {
				constructor = NewRouteTrafficLifecycleWithSlots
			}
			labs, err := constructor(f.backend, backend, route, monitor, 2)
			if err != nil {
				t.Fatal(err)
			}
			opts := ServerOptions{Verifier: f.verifier, Labs: labs, RuntimeID: multiProbeTestRuntimeID}
			if tt.dial {
				opts.ProxyUID = 1001
				opts.ProxyDial = func(context.Context, string, netip.AddrPort) (*net.TCPConn, error) {
					t.Error("unexpected dial")
					return nil, errLabInvalid
				}
			}
			socket := serveWith(t, func(ctx context.Context, listener *net.UnixListener) error {
				return ServeWith(ctx, listener, uint32(os.Getuid()), opts)
			})
			reply := rawRequest(t, socket, Request{Version: Version, Operation: OpHelperInfo})
			if !reply.OK || reply.Info == nil || reply.Info.Interface != tt.level {
				t.Fatalf("want interface %d: %+v", tt.level, reply.Info)
			}
		})
	}
}

func TestRouteProxyStreamIPC(t *testing.T) {
	p := newRouteProxyFixture(t)
	capability := p.capability(t, testProxyDestination)
	conn, ack, err := p.open(t, capability)
	if err != nil || !ack.OK {
		t.Fatalf("signed route stream refused: %+v %v", ack, err)
	}
	defer conn.Close()
	echoOnce(t, conn, "double-hop stream")
	if _, _, err := p.open(t, capability); ErrorCode(err) != CodeAuthorizationDenied {
		t.Fatalf("replayed capability: %v", err)
	}
	p.dials.mu.Lock()
	defer p.dials.mu.Unlock()
	if p.dials.calls != 1 || p.dials.namespace != p.lease.Namespace || p.dials.destination != testProxyDestination {
		t.Fatalf("dialed %d times in %q to %v", p.dials.calls, p.dials.namespace, p.dials.destination)
	}
}

func TestRouteProxyStreamMonitorOnlyIPC(t *testing.T) {
	f, windows, prep, lease := newRouteTrafficWindowFixture(t, false, unexpectedRouteTrafficMonitor(t))
	p := serveProxyFixture(t, f, windows, prep, lease, true)
	conn, ack, err := p.open(t, p.capability(t, testProxyDestination))
	if conn != nil || ack.OK || ErrorCode(err) != CodeRuntimeUnavailable || p.windowsOpened() != 0 {
		t.Fatalf("monitor-only proxy stream: %+v %v", ack, err)
	}
}

func TestRouteProxyStreamRefusesAnotherBinding(t *testing.T) {
	for _, tt := range []struct {
		name string
		edit func(*helperauth.Intent)
	}{
		{"generation", func(in *helperauth.Intent) { in.TunnelGeneration = ipcGenerationB }},
		{"reservation", func(in *helperauth.Intent) { in.ReservationID = isolationReservationB }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newRouteProxyFixture(t)
			intent := p.capability(t, testProxyDestination).Claims.Intent
			tt.edit(&intent)
			capability := p.f.mint(intent).Capability
			conn, ack, err := p.open(t, *capability)
			if conn != nil || ack.OK || ErrorCode(err) != CodeAuthorizationDenied || p.windowsOpened() != 0 {
				t.Fatalf("accepted a different binding: %+v %v", ack, err)
			}
			p.dials.mu.Lock()
			defer p.dials.mu.Unlock()
			if p.dials.calls != 0 {
				t.Fatal("a different binding reached the dial worker")
			}
		})
	}
}

func TestRouteProxyStreamClosedByRelease(t *testing.T) {
	testProxyStreamClosedByRelease(t, newRouteProxyFixture(t), 24)
}

func TestRouteProxyStreamRefusedWhileReleaseWaits(t *testing.T) {
	testProxyStreamRefusedWhileReleaseWaits(t, newRouteProxyFixture(t))
}

func TestRouteProxyStreamCapacity(t *testing.T) {
	testProxyStreamLimit(t, newRouteProxyFixture(t), 24)
}

func TestRouteProxyStreamWindowFailure(t *testing.T) {
	p := newRouteProxyFixture(t)
	p.windows.err = errors.New("kernel gate failed")
	if _, _, err := p.open(t, p.capability(t, testProxyDestination)); ErrorCode(err) != CodeLabFaulted {
		t.Fatalf("route gate failure: %v", err)
	}
	p.f.labs.mu.Lock()
	defer p.f.labs.mu.Unlock()
	state := p.f.labs.tunnelStates.current()
	if state.preparedLease != nil || p.f.labs.labs.peek(p.lease.ProfileID).State != LabFaulted {
		t.Fatal("route retained authorization after the failed gate")
	}
}

func TestRouteProxyStreamMonitorOverlay(t *testing.T) {
	template, _, _ := routeProbeEvidenceFixture(t)
	entered := make(chan *MonitorTrafficOverlay, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	monitor := routeMonitorTestBackend(func(ctx context.Context, _, generation string, _ netip.Addr, overlay *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		entered <- overlay
		select {
		case <-released:
		case <-ctx.Done():
			return MultiProbeObservation{}, ctx.Err()
		}
		_, exit := routeProbeAttemptObservations(template, generation, time.Now().UTC())
		return exit, nil
	})
	f, windows, prep, lease := newRouteTrafficWindowFixture(t, true, monitor)
	p := serveProxyFixture(t, f, windows, prep, lease, true)
	conn, _, err := p.open(t, p.capability(t, testProxyDestination))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	echoOnce(t, conn, "before monitoring")
	state := f.labs.tunnelStates.current()
	f.labs.mu.Lock()
	state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
	f.labs.mu.Unlock()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		for ctx.Err() == nil {
			renewed, err := f.labs.monitorProfilePreparedOnce(ctx, state)
			if err != nil || renewed != nil {
				done <- err
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		done <- ctx.Err()
	}()
	select {
	case overlay := <-entered:
		if overlay == nil || overlay.UID != 1001 || !overlay.Alive() {
			t.Fatalf("active route stream did not get a monitor overlay: %+v", overlay)
		}
	case <-ctx.Done():
		t.Fatal("route monitor did not start")
	}
	echoOnce(t, conn, "during monitoring")
	next := p.capability(t, testProxyDestination)
	dialCtx, stopDial := context.WithTimeout(ctx, 100*time.Millisecond)
	nextConn, _, _ := OpenProxyStream(dialCtx, p.socket, next)
	stopDial()
	if nextConn != nil {
		nextConn.Close()
		t.Fatal("a new dial was admitted during the monitor")
	}
	p.dials.mu.Lock()
	dials := p.dials.calls
	p.dials.mu.Unlock()
	if dials != 1 {
		t.Fatalf("a new dial reached the worker during monitoring: %d calls", dials)
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("route monitor did not finish")
	}
	echoOnce(t, conn, "after monitoring")
}

func TestRouteProxyStreamMixedTopology(t *testing.T) {
	f, route, prep, lease := newRouteTrafficWindowFixture(t, true, unexpectedRouteTrafficMonitor(t))
	f.labs.tunnelStates.maxSlots = 4
	other := f.createLab(t, tunnelTestProfile)
	single := newMultiProfileTestTunnel(netip.MustParseAddr("8.8.8.8"))
	backend := &multiProfileTestBackend{byNamespace: map[string]*fakeTrafficWindowBackend{
		lease.Namespace: route,
		other.Namespace: single,
	}}
	f.labs.tunnels, f.labs.generationProbes, f.labs.multiProbes = backend, backend, backend
	if _, err := f.execute(f.connectRequestFor(other)); err != nil {
		t.Fatal(err)
	}
	single.generation = ipcGenerationB
	otherLease := prepareIsolationLease(t, f, backend, other, isolationReservationB)
	p := serveProxyFixture(t, f, route, prep, lease, true)
	q := *p
	q.lease = otherLease.info
	double, _, err := p.open(t, p.capability(t, testProxyDestination))
	if err != nil {
		t.Fatal(err)
	}
	defer double.Close()
	solo, _, err := q.open(t, q.capability(t, testProxyDestination))
	if err != nil {
		t.Fatal(err)
	}
	defer solo.Close()
	echoOnce(t, double, "double hop")
	echoOnce(t, solo, "single hop")
	if _, err := callRequest(t.Context(), p.socket, revokeRequest(t, f, prep)); err != nil {
		t.Fatal(err)
	}
	_ = double.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := double.Read(make([]byte, 1)); err == nil {
		t.Fatal("released route still carried traffic")
	}
	echoOnce(t, solo, "single hop after route release")
}
