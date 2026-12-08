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

// The keeper can hold the profile guard while its current window winds down.
func awaitRouteProxyMonitor(ctx context.Context, labs *LabLifecycle, state *profileTunnelState) (*PreparedLeaseInfo, error) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if renewed, err := labs.monitorProfilePreparedOnce(ctx, state); renewed != nil || err != nil {
			return renewed, err
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
	return nil, ctx.Err()
}

func (p *proxyFixture) dialCount() int {
	p.dials.mu.Lock()
	defer p.dials.mu.Unlock()
	return p.dials.calls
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
	before := windows.opened
	f.labs.mu.Unlock()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := awaitRouteProxyMonitor(ctx, f.labs, state)
		done <- err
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
	queued := p.capability(t, testProxyDestination)
	dialCtx, stopDial := context.WithCancel(ctx)
	defer stopDial()
	type dialResult struct {
		ack ProxyStreamAck
		err error
	}
	dialDone := make(chan dialResult, 1)
	go func() {
		conn, ack, err := OpenProxyStream(dialCtx, p.socket, queued)
		if conn != nil {
			conn.Close()
		}
		dialDone <- dialResult{ack, err}
	}()
	plane := state.proxyPlane.Load()
	if plane == nil {
		t.Fatal("no active proxy plane during monitoring")
	}
	for {
		plane.mu.Lock()
		waiting := len(plane.queue) == 1 && plane.queue[0].req.Capability.Claims.Nonce == queued.Claims.Nonce
		plane.mu.Unlock()
		if waiting {
			break
		}
		select {
		case result := <-dialDone:
			t.Fatalf("stream completed before being queued: %+v", result)
		case <-ctx.Done():
			t.Fatal("stream never reached the admission queue")
		case <-time.After(10 * time.Millisecond):
		}
	}
	stopDial()
	select {
	case result := <-dialDone:
		if result.ack.OK || result.err == nil {
			t.Fatalf("canceled stream was admitted during the monitor: %+v", result)
		}
	case <-ctx.Done():
		t.Fatal("canceled stream did not return")
	}
	p.waitStreams(t, 1)
	if dials := p.dialCount(); dials != 1 {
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
	next, _, err := OpenProxyStream(ctx, p.socket, p.capability(t, testProxyDestination))
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	echoOnce(t, next, "in the next traffic window")
	if opened, dials := p.windowsOpened(), p.dialCount(); opened <= before || dials != 2 {
		t.Fatalf("post-renewal windows: %d (before %d), worker dials: %d (want 2)", opened, before, dials)
	}
}

func TestRouteProxyStreamChangedExitIP(t *testing.T) {
	template, _, _ := routeProbeEvidenceFixture(t)
	monitor := routeMonitorTestBackend(func(_ context.Context, _, generation string, _ netip.Addr, _ *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		_, exit := routeProbeAttemptObservations(template, generation, time.Now().UTC())
		exit.IPv4 = netip.MustParseAddr("8.8.8.8")
		for i := range exit.Sources {
			exit.Sources[i].IPv4 = exit.IPv4
		}
		return exit, nil
	})
	testRouteProxyStreamMonitorFailure(t, monitor, nil, errLabFaulted)
}

func TestRouteProxyStreamHealthExpired(t *testing.T) {
	p := newRouteProxyFixture(t)
	conn, _, err := p.open(t, p.capability(t, testProxyDestination))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	echoOnce(t, conn, "before health expiry")

	labs := p.f.labs
	// Taking the coordinator exclusively waits for the current fake window to close.
	// Expire health before the keeper checks whether it can open another window.
	labs.mu.Lock()
	labs.tunnelStates.current().preparedLease.monitor.expiresAt = time.Now().Add(-time.Second)
	opened := p.windows.opened
	labs.mu.Unlock()

	requireStreamsClosed(t, conn)
	p.waitPlaneGone(t)
	requireRouteProxyRefused(t, p, opened)
}

func TestRouteProxyStreamGenerationContradiction(t *testing.T) {
	monitor := routeMonitorTestBackend(func(context.Context, string, string, netip.Addr, *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		return MultiProbeObservation{}, errors.Join(ErrRouteMonitorGenerationMismatch, ErrProbeSourceUnavailable)
	})
	p := testRouteProxyStreamMonitorFailure(t, monitor, nil, errLabUncertain)
	requireRouteProxyRetirementBlocked(t, p)
}

func TestRouteProxyStreamMonitorCleanupFailure(t *testing.T) {
	monitor := routeMonitorTestBackend(func(context.Context, string, string, netip.Addr, *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		return MultiProbeObservation{}, errors.New("injected monitor failure")
	})
	p := testRouteProxyStreamMonitorFailure(t, monitor, errors.New("injected cleanup failure"), errLabUncertain)
	requireRouteProxyRetirementBlocked(t, p)
}

func testRouteProxyStreamMonitorFailure(t *testing.T, monitor routeMonitorTestBackend, cleanupErr, wantErr error) *proxyFixture {
	t.Helper()
	checked := 0
	checkOverlay := routeMonitorTestBackend(func(ctx context.Context, namespace, generation string, ip netip.Addr, overlay *MonitorTrafficOverlay) (MultiProbeObservation, error) {
		checked++
		if overlay == nil || overlay.UID != 1001 || !overlay.Alive() {
			t.Error("monitor failed without exercising the active stream overlay")
		}
		return monitor(ctx, namespace, generation, ip, overlay)
	})
	f, windows, prep, lease := newRouteTrafficWindowFixture(t, true, checkOverlay)
	windows.cleanupErr = cleanupErr
	p := serveProxyFixture(t, f, windows, prep, lease, true)
	conn, _, err := p.open(t, p.capability(t, testProxyDestination))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	echoOnce(t, conn, "before monitor failure")

	labs := f.labs
	state := labs.tunnelStates.current()
	labs.mu.Lock()
	prepared := state.preparedLease
	prepared.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)
	health, opened := prepared.monitor, windows.opened
	labs.mu.Unlock()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	renewed, err := awaitRouteProxyMonitor(ctx, labs, state)
	if renewed != nil || !errors.Is(err, wantErr) || (cleanupErr != nil && !errors.Is(err, cleanupErr)) || checked != 1 {
		t.Fatalf("monitor returned lease %+v, error %v, after %d checks", renewed, err, checked)
	}
	labs.mu.Lock()
	currentHealth := prepared.monitor
	labs.mu.Unlock()
	if currentHealth != health {
		t.Fatal("failed monitor changed the prior health")
	}
	requireStreamsClosed(t, conn)
	p.waitPlaneGone(t)
	requireRouteProxyRefused(t, p, opened)
	return p
}

func requireRouteProxyRefused(t *testing.T, p *proxyFixture, opened int) {
	t.Helper()
	conn, ack, err := p.open(t, p.capability(t, testProxyDestination))
	if conn != nil {
		conn.Close()
	}
	if conn != nil || ack.OK || ack.Code != CodeAuthorizationDenied || ErrorCode(err) != CodeAuthorizationDenied {
		t.Fatalf("faulted route admitted another stream: %+v %v", ack, err)
	}
	if windows, dials := p.windowsOpened(), p.dialCount(); windows != opened || dials != 1 {
		t.Fatalf("faulted route opened %d windows (want %d) and dialed %d times (want 1)", windows, opened, dials)
	}
	labs := p.f.labs
	labs.mu.Lock()
	defer labs.mu.Unlock()
	if labs.tunnelStates.current().preparedLease != nil || labs.labs.peek(p.lease.ProfileID).State != LabFaulted {
		t.Fatal("faulted route retained stream authorization")
	}
}

func requireRouteProxyRetirementBlocked(t *testing.T, p *proxyFixture) {
	t.Helper()
	record := p.f.labs.candidateRetirementSnapshot(p.lease.ReservationNonce)
	if record == nil || record.retired || record.candidate != p.lease.CandidateInfo || record.reservationID != p.lease.ReservationID {
		t.Fatalf("fault lost the original unretired reservation record: %+v", record)
	}
	resp := rawRequest(t, p.socket, revokeRequest(t, p.f, p.prep))
	if resp.OK || resp.Code != CodeStateUncertain || resp.RevokedLease != nil {
		t.Fatalf("expected retirement refusal without a receipt: %+v", resp)
	}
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
	requireStreamsClosed(t, double)
	echoOnce(t, solo, "single hop after route release")
}
