package helperipc

import (
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// overlayProbeBackend records the overlays the monitor offers.
type overlayProbeBackend struct {
	*fakeGenerationProbeBackend

	overlays []MonitorTrafficOverlay
	plain    int
}

func (b *overlayProbeBackend) ProbeConfiguredMultiForGeneration(ctx context.Context, namespace, generation string) (
	MultiProbeObservation, error) {
	b.plain++
	return b.fakeGenerationProbeBackend.ProbeConfiguredMultiForGeneration(ctx, namespace, generation)
}

func (b *overlayProbeBackend) ProbeConfiguredMultiForGenerationWithOverlay(ctx context.Context, namespace,
	generation string, overlay MonitorTrafficOverlay) (MultiProbeObservation, error) {
	b.overlays = append(b.overlays, overlay)
	return b.fakeGenerationProbeBackend.ProbeConfiguredMultiForGeneration(ctx, namespace, generation)
}

// newPreparedTestPlane is a plane bound to p, as the keeper publishes one.
func newPreparedTestPlane(t *testing.T, p *preparedEgressLease) *proxyPlane {
	t.Helper()

	intent, err := preparedRevocationIntent(p)
	if err != nil {
		t.Fatal(err)
	}

	plane := newProxyPlane(context.Background(), p.info.ProfileID, p.info.ReservationID)
	plane.revocationIntent = intent
	t.Cleanup(plane.cancel)

	return plane
}

func TestEgressMonitorTrafficOverlay(t *testing.T) {
	const proxyUID = 998

	for _, mode := range []string{
		"streaming", "no plane", "no stream", "cancelled plane", "other reservation", "other generation", "other profile",
		"no UID", "plain backend",
	} {
		t.Run(mode, func(t *testing.T) {
			f, backend, req := newPreparedLeaseFixture(t)

			if _, err := runPrepareLease(f, req); err != nil {
				t.Fatal(err)
			}

			probes := &overlayProbeBackend{fakeGenerationProbeBackend: backend}
			if mode != "plain backend" {
				f.labs.generationProbes = probes
			}

			p := f.labs.tunnelStates.current().preparedLease
			p.monitor.checkedAt = p.monitor.checkedAt.Add(-egressMonitorInterval)
			admittedOn := p.monitor.expiresAt

			plane := newPreparedTestPlane(t, p)
			plane.uid = proxyUID
			plane.streams[testProxyStream(t)] = struct{}{}

			switch mode {
			case "no stream":
				clear(plane.streams)
			case "cancelled plane":
				plane.cancel()
			case "other reservation":
				plane.reservationID = "reservation_ffffffffffffffffffffffffffffffff"
			case "other generation":
				plane.revocationIntent.TunnelGeneration = ipcGenerationB
			case "other profile":
				plane.profileID = tunnelTestProfile
			case "no UID":
				plane.uid = 0
			}

			if mode != "no plane" {
				f.labs.tunnelStates.current().proxyPlane.Store(plane)
			}

			calls := backend.calls

			if err := f.labs.monitorPreparedOnce(context.Background()); err != nil {
				t.Fatal(err)
			}

			if backend.calls != calls+1 || !p.monitor.fresh(time.Now()) || p.monitor.expiresAt.Equal(admittedOn) {
				t.Fatal("monitor did not renew health")
			}

			if mode != "streaming" {
				if len(probes.overlays) != 0 {
					t.Fatalf("overlay offered without running streams of this reservation: %+v", probes.overlays)
				}

				return
			}

			if len(probes.overlays) != 1 || probes.plain != 0 {
				t.Fatalf("overlay not offered: %d overlays, %d plain probes", len(probes.overlays), probes.plain)
			}

			overlay := probes.overlays[0]

			// The UID is the keeper's, the health the one the streams were admitted on.
			if overlay.UID != proxyUID || !overlay.HealthUntil.Equal(admittedOn) || overlay.Alive == nil || !overlay.Alive() {
				t.Fatalf("unexpected overlay: %+v", overlay)
			}

			plane.close(errLabAuthorization)

			if overlay.Alive() {
				t.Fatal("overlay still alive after its plane closed")
			}
		})
	}
}

// With streams running, a dial in flight or requests waiting, the check is due as soon as the keeper
// can open no more windows, not at the routine interval: the overlay then follows the last window
// without a gap, and a waiting request gets a window sooner. Only streams get the overlay.
func TestEgressMonitorDueWhenWindowsEnd(t *testing.T) {
	for _, mode := range []string{
		"no streams", "streams", "streams of another generation", "queued request", "dial in flight", "idle plane",
		"closing plane",
	} {
		t.Run(mode, func(t *testing.T) {
			f, backend, req := newPreparedLeaseFixture(t)

			if _, err := runPrepareLease(f, req); err != nil {
				t.Fatal(err)
			}

			probes := &overlayProbeBackend{fakeGenerationProbeBackend: backend}
			f.labs.generationProbes = probes

			p := f.labs.tunnelStates.current().preparedLease
			now := time.Now()

			// Not due by the interval for 15 s, but a window would need more health than is left
			// before renewBy.
			p.monitor.checkedAt = now.Add(-egressMonitorInterval + 15*time.Second)
			p.monitor.expiresAt = now.Add(egressMonitorBudget + trafficWindowMinHealth - time.Second)

			if !p.monitor.fresh(now) || p.monitor.due(now) {
				t.Fatal("unexpected fixture health")
			}

			if mode != "no streams" {
				plane := newPreparedTestPlane(t, p)
				plane.uid = 998

				switch mode {
				case "streams", "streams of another generation":
					plane.streams[testProxyStream(t)] = struct{}{}
				case "queued request":
					plane.queue = append(plane.queue, &proxyRequest{ctx: context.Background()})
				case "dial in flight":
					plane.inflight = 1
				case "closing plane":
					plane.queue = append(plane.queue, &proxyRequest{ctx: context.Background()})
					plane.closing = true
				}

				if mode == "streams of another generation" {
					plane.revocationIntent.TunnelGeneration = ipcGenerationB
				}

				f.labs.tunnelStates.current().proxyPlane.Store(plane)
			}

			// Only work on the monitored lease's open plane brings the check forward.
			early := mode == "streams" || mode == "queued request" || mode == "dial in flight"
			streaming := mode == "streams"

			calls := backend.calls

			if err := f.labs.monitorPreparedOnce(context.Background()); err != nil {
				t.Fatal(err)
			}

			if checked := backend.calls == calls+1; checked != early {
				t.Fatalf("check ran: %v, expected: %v", checked, early)
			}

			if streaming && len(probes.overlays) != 1 {
				t.Fatal("early check without the overlay")
			}

			// A request not yet admitted is never let through a monitor check.
			if !streaming && len(probes.overlays) != 0 {
				t.Fatalf("overlay offered without a running stream: %+v", probes.overlays)
			}
		})
	}
}

// A check that itself ended after the windows' end does not run again at once: no window could have
// opened, and a slow check repeated back to back would probe without pause.
func TestEgressMonitorNotDueAgainAfterSlowCheck(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	p := f.labs.tunnelStates.current().preparedLease
	now := time.Now()

	// A check that took 18 s: it ended 2 s after the last moment a window could open.
	p.monitor.expiresAt = now.Add(egressMonitorBudget + trafficWindowMinHealth - 2*time.Second)
	p.monitor.checkedAt = now.Add(-time.Second)

	plane := newPreparedTestPlane(t, p)
	plane.uid = 998
	plane.streams[testProxyStream(t)] = struct{}{}
	f.labs.tunnelStates.current().proxyPlane.Store(plane)

	calls := backend.calls

	if err := f.labs.monitorPreparedOnce(context.Background()); err != nil || backend.calls != calls {
		t.Fatalf("slow check repeated at once: %v", err)
	}
}

func TestEgressMonitorYieldsToWaitingRelease(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	p := f.labs.tunnelStates.current().preparedLease
	p.monitor.checkedAt = p.monitor.checkedAt.Add(-egressMonitorInterval)
	calls := backend.calls

	intent, err := preparedRevocationIntent(p)
	if err != nil {
		t.Fatal(err)
	}

	health := p.monitor
	end := f.labs.proxyReleases.begin(intent)
	err = f.labs.monitorPreparedOnce(context.Background())
	end()

	if err != nil || backend.calls != calls || p.monitor != health {
		t.Fatalf("check started while its release waited: %v", err)
	}

	other := intent
	other.ReservationID = isolationReservationB
	endOther := f.labs.proxyReleases.begin(other)
	err = f.labs.monitorPreparedOnce(context.Background())
	endOther()

	if err != nil || backend.calls != calls+1 {
		t.Fatalf("another reservation's release held the check back: %v", err)
	}

	p.monitor.checkedAt = p.monitor.checkedAt.Add(-egressMonitorInterval)
	calls = backend.calls

	if err := f.labs.monitorPreparedOnce(context.Background()); err != nil || backend.calls != calls+1 {
		t.Fatalf("check not resumed after the release: %v", err)
	}
}

// A monitor that sees another address faults the lab and closes the running streams; the durable
// hold is the controller's.
func TestEgressMonitorDriftClosesStreams(t *testing.T) {
	f, backend, req := newPreparedLeaseFixture(t)

	if _, err := runPrepareLease(f, req); err != nil {
		t.Fatal(err)
	}

	probes := &overlayProbeBackend{fakeGenerationProbeBackend: backend}
	f.labs.generationProbes = probes

	p := f.labs.tunnelStates.current().preparedLease
	p.monitor.checkedAt = p.monitor.checkedAt.Add(-egressMonitorInterval)

	plane := newPreparedTestPlane(t, p)
	plane.uid = 998
	plane.streams[testProxyStream(t)] = struct{}{}
	f.labs.tunnelStates.current().proxyPlane.Store(plane)

	backend.mutate = func(o *MultiProbeObservation) {
		ip := netip.MustParseAddr("8.8.8.8")
		o.IPv4 = ip

		for i := range o.Sources {
			o.Sources[i].IPv4 = ip
		}
	}

	if err := f.labs.monitorPreparedOnce(context.Background()); err == nil {
		t.Fatal("drift accepted")
	}

	if len(probes.overlays) != 1 || f.labs.tunnelStates.current().preparedLease != nil || f.labs.labs.peek(f.lab.ProfileID).State != LabFaulted ||
		f.labs.tunnelStates.current().proxyPlane.Load() != nil || plane.ctx.Err() == nil || plane.streaming() {
		t.Fatal("drift left the streams or the lab running")
	}
}

// testProxyStream is an admitted stream over real sockets, so that closing it closes something.
func testProxyStream(t *testing.T) *proxyStreamState {
	t.Helper()

	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()

	target, err := net.DialTCP("tcp4", nil, tcp.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}

	destination, err := tcp.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}

	dir, err := os.MkdirTemp("", "egl")
	if err != nil {
		t.Fatal(err)
	}

	unix, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close()

	client, err := net.DialUnix("unix", nil, unix.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}

	server, err := unix.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())

	t.Cleanup(func() {
		cancel()
		_ = destination.Close()
		_ = server.Close()
		_ = client.Close()
		_ = target.Close()
		_ = os.RemoveAll(dir)
	})

	return &proxyStreamState{ctx: ctx, cancel: cancel, client: server, target: target}
}
