package helperipc

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"testing"
	"time"
)

type fakeTrafficWindowBackend struct {
	*fakeGenerationProbeBackend

	opened       int
	healthUntil  time.Time
	expectedIPv4 netip.Addr // 8.8.4.4 when invalid
	err          error
	window       time.Duration // the run deadline, like the kernel element's; 2 s when zero
	inWindow     func()        // runs in each open window, before its run
}

func (b *fakeTrafficWindowBackend) WithTrafficWindow(
	ctx context.Context,
	namespace, generation string,
	expectedIP netip.Addr,
	uid uint32,
	healthUntil time.Time,
	run func(context.Context) error,
) error {
	b.opened++
	b.healthUntil = healthUntil

	wantIP := b.expectedIPv4
	if !wantIP.IsValid() {
		wantIP = netip.MustParseAddr("8.8.4.4")
	}

	if generation != b.generation || expectedIP != wantIP || uid != 1001 || !time.Now().Before(healthUntil) {
		return errLabInvalid
	}

	if b.err != nil {
		return b.err
	}

	window := b.window
	if window == 0 {
		window = 2 * time.Second
	}

	runCtx, cancel := context.WithTimeout(ctx, window)
	defer cancel()

	if b.inWindow != nil {
		b.inWindow()
	}

	// As the real gate: a run that outlives its window, or a cancelled window, fails.
	return errors.Join(run(runCtx), runCtx.Err())
}

func newTrafficWindowFixture(t *testing.T) (*tunnelFixture, *fakeTrafficWindowBackend, Request, PreparedLeaseInfo) {
	t.Helper()

	f, backend, req := newPreparedLeaseFixture(t)

	result, err := runPrepareLease(f, req)
	if err != nil {
		t.Fatal(err)
	}

	windows := &fakeTrafficWindowBackend{fakeGenerationProbeBackend: backend}
	f.labs.generationProbes = windows

	return f, windows, req, result
}

func TestPreparedTrafficWindow(t *testing.T) {
	f, windows, _, result := newTrafficWindowFixture(t)
	p := f.labs.tunnelStates.current().preparedLease
	info, evidence, health := p.info, p.evidence, p.monitor

	called := false
	run := func(context.Context) error {
		called = true
		return nil
	}

	if err := f.labs.WithPreparedTrafficWindow(context.Background(), result.ReservationID, 1001, run); err != nil ||
		!called || windows.opened != 1 {
		t.Fatalf("valid traffic window refused: %v", err)
	}

	if f.labs.tunnelStates.current().preparedLease != p || p.info != info || p.evidence != evidence || p.monitor != health ||
		!windows.healthUntil.Equal(health.renewBy()) ||
		f.labs.labs.peek(f.lab.ProfileID).State != LabTunnelConfigured {
		t.Fatal("traffic window changed the lease or outlived the renewal deadline")
	}

	called = false
	p.monitor.expiresAt = time.Now().Add(-time.Second)

	err := f.labs.WithPreparedTrafficWindow(context.Background(), result.ReservationID, 1001, run)
	if err == nil || called || windows.opened != 1 || f.labs.tunnelStates.current().preparedLease != nil || windows.cleanups != 1 ||
		f.labs.labs.peek(f.lab.ProfileID).State != LabFaulted {
		t.Fatal("expired monitoring health allowed traffic")
	}
}

func TestPreparedTrafficWindowRefusals(t *testing.T) {
	// The kernel's 10 s, the 2 s close budget and the backend's checks.
	if trafficWindowMinHealth != 14*time.Second {
		t.Fatalf("minimum health %s", trafficWindowMinHealth)
	}

	run := func(context.Context) error {
		t.Fatal("worker ran without a window")
		return nil
	}

	for _, mode := range []string{
		"wrong reservation", "root UID", "busy lifecycle", "monitor due", "renewal too close", "renewal due soon",
		"backend too late", "backend busy",
	} {
		t.Run(mode, func(t *testing.T) {
			f, windows, _, result := newTrafficWindowFixture(t)
			p := f.labs.tunnelStates.current().preparedLease
			id, uid := result.ReservationID, uint32(1001)

			var want error

			switch mode {
			case "wrong reservation":
				id, want = "reservation_ffffffffffffffffffffffffffffffff", errLabAuthorization
			case "root UID":
				uid, want = 0, errLabInvalid
			case "busy lifecycle":
				want = errLabBusy
				f.labs.mu.Lock()
				defer f.labs.mu.Unlock()
			case "monitor due":
				p.monitor.checkedAt = p.monitor.checkedAt.Add(-egressMonitorInterval)
				want = errLabBusy
			case "renewal too close":
				p.monitor.expiresAt = time.Now().Add(egressMonitorBudget + trafficWindowMinHealth - time.Second)
				want = errLabBusy
			case "renewal due soon":
				// Not due yet, but the monitor renews 30 s before the health expires.
				p.monitor.expiresAt = time.Now().Add(egressMonitorBudget + 5*time.Second)
				want = errLabBusy
			case "backend too late":
				windows.err = ErrTrafficWindowTooLate
				want = errLabBusy
			case "backend busy":
				windows.err = fmt.Errorf("%w: namespace busy", ErrTrafficWindowBusy)
				want = errLabBusy
			}

			err := f.labs.WithPreparedTrafficWindow(context.Background(), id, uid, run)
			opened := 0
			if mode == "backend too late" || mode == "backend busy" {
				opened = 1
			}

			if !errors.Is(err, want) || windows.opened != opened || windows.cleanups != 0 || f.labs.tunnelStates.current().preparedLease != p ||
				f.labs.labs.peek(f.lab.ProfileID).State != LabTunnelConfigured {
				t.Fatalf("unexpected refusal: %v", err)
			}
		})
	}
}

func TestPreparedTrafficWindowFaults(t *testing.T) {
	for _, mode := range []string{"generation drift", "window failed", "cleanup failed"} {
		t.Run(mode, func(t *testing.T) {
			f, windows, req, result := newTrafficWindowFixture(t)

			switch mode {
			case "generation drift":
				windows.generation = ipcGenerationB
			case "window failed":
				windows.err = errors.New("synthetic gate failure")
			case "cleanup failed":
				f.labs.tunnelStates.current().preparedLease.monitor.expiresAt = time.Now().Add(-time.Second)
				windows.cleanupErr = errors.New("cleanup failed")
			}

			err := f.labs.WithPreparedTrafficWindow(context.Background(), result.ReservationID, 1001,
				func(context.Context) error { return nil })

			if err == nil || f.labs.tunnelStates.current().preparedLease != nil || f.labs.labs.peek(f.lab.ProfileID).State != LabFaulted {
				t.Fatal("failed window did not fault the lab")
			}

			record := f.labs.candidateRetirements[req.Intent.ReservationNonce]
			if record == nil || record.retired != (mode == "window failed") {
				t.Fatal("incorrect retirement after a failed window")
			}

			if (mode == "window failed") != (windows.opened == 1) {
				t.Fatal("window opened when it must not")
			}
		})
	}
}

func TestPreparedTrafficWindowChainsPastInterval(t *testing.T) {
	f, windows, _, result := newTrafficWindowFixture(t)
	p := f.labs.tunnelStates.current().preparedLease
	p.monitor.checkedAt = p.monitor.checkedAt.Add(-egressMonitorInterval + 5*time.Second)

	if err := f.labs.WithPreparedTrafficWindow(context.Background(), result.ReservationID, 1001,
		func(context.Context) error { return nil }); err != nil || windows.opened != 1 ||
		!windows.healthUntil.Equal(p.monitor.renewBy()) || !windows.healthUntil.After(p.monitor.nextDue()) {
		t.Fatalf("window refused past the routine check: %v", err)
	}
}
