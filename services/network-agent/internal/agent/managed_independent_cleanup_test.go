package agent

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestManagedCleanupBesideTraffic(t *testing.T) {
	for _, mode := range []string{"disconnect", "cleanup stage", "probe failure", "single-source probe failure",
		"table removal failure"} {
		t.Run(mode, func(t *testing.T) {
			f, _, gates := newConcurrentProbeFixture(t, registryNSA)

			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()

			a, b := f.b.tunnels[registryNSA], f.b.tunnels[registryNSB]

			if mode == "table removal failure" {
				f.stuck[a.table] = true
			}

			f.b.multiProbe.run = func(context.Context, string, managedProbeHTTPSource) ([]byte, error) {
				return nil, errors.New("synthetic probe failure")
			}

			if mode == "single-source probe failure" {
				f.b.multiProbe = nil
				f.b.vpn.probe = func(context.Context, string, string) ([]byte, error) {
					return nil, errors.New("synthetic probe failure")
				}
			}

			var unguarded atomic.Bool

			f.onIP = func(args []string) {
				if slices.Equal(args, []string{"-n", registryNSA, "link", "del", "dev", labWGInterface}) {
					if release, ok := f.b.sealed.manager.tryLockTrafficNamespace(registryNSA); ok {
						release()
						unguarded.Store(true)
					}
				}
			}

			entered := make(chan struct{})
			finish := make(chan struct{})
			windowDone := make(chan error, 1)
			cleanupDone := make(chan error, 1)

			go func() {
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
				t.Fatal("B's window never opened")
			}

			go func() {
				switch mode {
				case "disconnect", "table removal failure":
					cleanupDone <- f.b.Disconnect(ctx, registryNSA)
				case "cleanup stage":
					cleanupDone <- f.b.CleanupStage(ctx, registryNSA)
				case "probe failure":
					_, err := f.b.ProbeConfiguredMultiForGeneration(ctx, registryNSA, a.generation)
					cleanupDone <- err
				case "single-source probe failure":
					_, err := f.b.ProbeConfigured(ctx, registryNSA)
					cleanupDone <- err
				}
			}()

			var cleanupErr error

			select {
			case cleanupErr = <-cleanupDone:
			case <-time.After(3 * time.Second):
				cancel()
				<-windowDone
				<-cleanupDone

				t.Fatal("A's cleanup waited for B's window")
			}

			if !gates[registryNSB].open {
				t.Error("A's cleanup interrupted B's gate")
			}

			if unguarded.Load() {
				t.Error("A's link was removed without A's namespace guard")
			}

			switch mode {
			case "probe failure", "single-source probe failure":
				if !errors.Is(cleanupErr, ErrManagedProbeFailed) || errors.Is(cleanupErr, ErrManagedTunnelUncertain) {
					t.Errorf("probe failure lost: %v", cleanupErr)
				}
			case "table removal failure":
				if cleanupErr == nil || f.b.tunnels[registryNSA] != a || !a.linkRemoved || !a.faulted {
					t.Error("an uncertain cleanup lost ownership")
				}

				if _, exists := f.b.vpn.underlay[registryNSA]; !exists {
					t.Error("an uncertain cleanup forgot the underlay")
				}

				delete(f.stuck, a.table)

				if err := f.b.CleanupStage(ctx, registryNSA); err != nil {
					t.Errorf("cleanup retry: %v", err)
				}
			default:
				if cleanupErr != nil {
					t.Errorf("cleanup failed: %v", cleanupErr)
				}
			}

			if f.b.tunnels[registryNSA] != nil {
				t.Error("A's tunnel still tracked")
			}

			if _, exists := f.b.vpn.underlay[registryNSA]; exists {
				t.Error("A's underlay still tracked")
			}

			if k := f.kernels[registryNSA]; k.name != "" || k.tableRemovals != 1 {
				t.Error("A's link or table left in the kernel")
			}

			if f.b.tunnels[registryNSB] != b || b.faulted || b.linkRemoved {
				t.Error("A's cleanup touched B")
			}

			close(finish)

			if err := <-windowDone; err != nil {
				t.Fatal(err)
			}

			f.requireHealthy(t, registryNSB)
		})
	}
}

func TestManagedRootLinkCleanup(t *testing.T) {
	f, gates := newConcurrentTrafficFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	if err := f.b.Disconnect(ctx, registryNSB); err != nil {
		t.Fatal(err)
	}

	kb := f.kernels[registryNSB]
	kb.failMove, kb.failDelete = true, true

	if err := f.connect(t, registryNSB, registryLinkB); !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("unexpected error: %v", err)
	}

	stuck := f.b.tunnels[registryNSB]
	if stuck == nil || !stuck.faulted || kb.name != registryLinkB || kb.namespace != "" {
		t.Fatal("invalid root link fixture")
	}

	kb.failMove, kb.failDelete = false, false

	a := f.b.tunnels[registryNSA]
	entered := make(chan struct{})
	finish := make(chan struct{})
	windowDone := make(chan error, 1)

	go func() {
		windowDone <- f.b.WithTrafficWindow(ctx, registryNSA, a.generation, a.expectedIPv4, trafficCaptureUID,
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
		t.Fatalf("A's window refused: %v", err)
	}

	cleanupDone := make(chan error, 1)

	go func() { cleanupDone <- f.b.CleanupStage(ctx, registryNSB) }()

	select {
	case err := <-cleanupDone:
		t.Fatalf("a root link removed beside a traffic window: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	if err := f.b.WithTrafficWindow(ctx, registryNSB, stuck.generation, stuck.expectedIPv4, trafficCaptureUID,
		time.Now().Add(time.Minute), func(context.Context) error { return nil }); err == nil {
		t.Error("a window opened on a tunnel waiting for its cleanup")
	}

	close(finish)

	if err := <-windowDone; err != nil {
		t.Fatal(err)
	}

	if err := <-cleanupDone; err != nil {
		t.Fatalf("root cleanup: %v", err)
	}

	if f.b.tunnels[registryNSB] != nil || kb.name != "" || kb.tableRemovals != 2 {
		t.Fatal("root link or its table left")
	}

	if gates[registryNSA].opened != 1 {
		t.Fatal("A's window was not the only one")
	}

	f.requireHealthy(t, registryNSA)

	if err := f.connect(t, registryNSB, registryLinkB); err != nil {
		t.Fatal(err)
	}

	replacement := f.b.tunnels[registryNSB]

	for _, faulted := range []bool{false, true} {
		replacement.faulted = faulted

		if err := f.b.cleanupRootAttempt(ctx, stuck); !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("a stale root cleanup was accepted (replacement faulted: %v): %v", faulted, err)
		}

		if f.b.tunnels[registryNSB] != replacement || kb.name != labWGInterface {
			t.Fatal("a stale root cleanup removed the replacement")
		}
	}

	if err := f.b.Disconnect(ctx, registryNSB); err != nil {
		t.Fatal(err)
	}

	if err := f.b.cleanupRootAttempt(ctx, stuck); err != nil {
		t.Fatalf("root cleanup of a removed tunnel: %v", err)
	}
}

func TestRecoveryScanWaitsForManagedCleanup(t *testing.T) {
	f := newRegistryFixture(t)
	m := f.b.sealed.manager

	var cleaning atomic.Bool

	env := &f.b.sealed.recovery.env
	listNamespaces := env.listNamespaces
	env.listNamespaces = func() ([]string, error) {
		if cleaning.Load() {
			t.Error("recovery listed namespaces during a managed cleanup")
		}

		return listNamespaces()
	}

	release, ok := m.tryLockTrafficNamespace(registryNSA)
	if !ok {
		t.Fatal("namespace guard refused")
	}

	cleaning.Store(true)

	scanned := make(chan error, 1)

	go func() {
		_, err := f.b.sealed.recovery.Scan(context.Background())
		scanned <- err
	}()

	select {
	case err := <-scanned:
		t.Fatalf("recovery scanned during a managed cleanup: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	cleaning.Store(false)
	release()

	if err := <-scanned; err != nil {
		t.Fatal(err)
	}
}

func TestManagedDisconnectRefusesOtherAttempts(t *testing.T) {
	f := newRegistryFixture(t)
	ctx := context.Background()
	m := f.b.sealed.manager
	ka := f.kernels[registryNSA]

	if err := f.connect(t, registryNSA, registryLinkA); err != nil {
		t.Fatal(err)
	}

	old := f.b.tunnels[registryNSA]

	if err := f.b.Disconnect(ctx, registryNSA); err != nil {
		t.Fatal(err)
	}

	if err := f.connect(t, registryNSA, registryLinkA); err != nil {
		t.Fatal(err)
	}

	current := f.b.tunnels[registryNSA]
	if current.alias != old.alias || current.table != old.table || current.mark != old.mark {
		t.Fatal("invalid fixture: the replacement must look like the old attempt in the kernel")
	}

	disconnect := func(attempt *managedTunnel) error {
		m.mu.Lock()
		defer m.mu.Unlock()

		return f.b.disconnectLocked(ctx, attempt)
	}

	for _, removed := range []bool{true, false} {
		old.linkRemoved = removed

		if err := disconnect(old); !errors.Is(err, ErrManagedTunnelUncertain) || ka.name != labWGInterface {
			t.Fatalf("a stale attempt removed its replacement's link (link removed: %v): %v", removed, err)
		}
	}

	if err := disconnect(current); !errors.Is(err, ErrManagedTunnelUncertain) || ka.name != labWGInterface {
		t.Fatalf("a tunnel not marked faulted was removed: %v", err)
	}

	f.requireHealthy(t, registryNSA)

	recorded := f.b.vpn.underlay[registryNSA]
	f.b.vpn.underlay[registryNSA] = underlayTunnel{table: recorded.table, mark: recorded.mark + 1, endpoint: recorded.endpoint}

	if err := f.b.Disconnect(ctx, registryNSA); !errors.Is(err, ErrManagedTunnelUncertain) || ka.name != labWGInterface ||
		ka.tableRemovals != 1 {
		t.Fatalf("a disconnect went ahead with another underlay record: %v", err)
	}

	f.b.vpn.underlay[registryNSA] = recorded

	if err := f.b.Disconnect(ctx, registryNSA); err != nil || f.b.tunnels[registryNSA] != nil {
		t.Fatalf("disconnect after the record was restored: %v", err)
	}
}

func TestManagedRecordsBesideCleanup(t *testing.T) {
	f := newRegistryFixture(t)
	f.connectBoth(t)

	ctx := context.Background()

	release, ok := f.b.sealed.manager.tryLockTrafficNamespace(registryNSB)
	if !ok {
		t.Fatal("namespace guard refused")
	}
	defer release()

	stop := make(chan struct{})
	readerDone := make(chan error, 3)

	// Each reader alone, so that no lock of another one orders its reads.
	for _, read := range []func() error{
		func() error {
			if f.b.trackedTunnel(registryNSB) == nil {
				return errors.New("B's tunnel record went missing")
			}

			return nil
		},
		func() error {
			if _, tracked := f.b.vpn.trackedUnderlay(registryNSB); !tracked {
				return errors.New("B's underlay record went missing")
			}

			return nil
		},
		func() error { return f.b.vpn.verifyUnderlayTableLocked(ctx, registryNSB) },
	} {
		go func() {
			for {
				select {
				case <-stop:
					readerDone <- nil
					return
				default:
				}

				if err := read(); err != nil {
					readerDone <- err
					return
				}
			}
		}()
	}

	err := f.b.Disconnect(ctx, registryNSA)

	close(stop)

	for range 3 {
		if readErr := <-readerDone; readErr != nil {
			t.Fatal(readErr)
		}
	}

	if err != nil || f.b.tunnels[registryNSA] != nil {
		t.Fatalf("A's cleanup beside B's readers: %v", err)
	}
}

func TestManagedProbeLeavesRootLinkToCleanup(t *testing.T) {
	f, windows, _ := newConcurrentProbeFixture(t, registryNSA)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	a, ka := f.b.tunnels[registryNSA], f.kernels[registryNSA]

	f.b.multiProbe.run = func(_ context.Context, _ string, source managedProbeHTTPSource) ([]byte, error) {
		f.kernelMu.Lock()
		ka.namespace, ka.name = "", a.rootName
		f.kernelMu.Unlock()

		return syntheticSourceBody(source, "8.8.4.4"), nil
	}

	_, err := f.b.ProbeConfiguredMultiForGeneration(ctx, registryNSA, a.generation)
	if !errors.Is(err, ErrManagedProbeFailed) || !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("unexpected error: %v", err)
	}

	if f.b.tunnels[registryNSA] != a || !a.faulted || a.linkRemoved || ka.name == "" || windows[registryNSA].open {
		t.Fatal("a failed probe removed a link in the root namespace")
	}

	if err := f.b.CleanupStage(ctx, registryNSA); err != nil {
		t.Fatal(err)
	}

	if f.b.tunnels[registryNSA] != nil || ka.name != "" || ka.tableRemovals != 1 {
		t.Fatal("the root link or its table was left")
	}

	f.requireHealthy(t, registryNSB)
}

func TestRetireManagedRecordsRefuses(t *testing.T) {
	f := newRegistryFixture(t)
	f.connectBoth(t)

	a, b := f.b.tunnels[registryNSA], f.b.tunnels[registryNSB]
	recorded := f.b.vpn.underlay[registryNSA]
	other := underlayTunnel{table: recorded.table, mark: recorded.mark + 1, endpoint: recorded.endpoint}

	for name, tt := range map[string]struct {
		attempt              *managedTunnel
		expected             underlayTunnel
		faulted, linkRemoved bool
	}{
		"not faulted":       {a, recorded, false, true},
		"link not removed":  {a, recorded, true, false},
		"other record":      {a, other, true, true},
		"other namespace's": {b, recorded, true, true},
		"untracked attempt": {&managedTunnel{namespace: registryNSA}, recorded, true, true},
	} {
		tt.attempt.faulted, tt.attempt.linkRemoved = tt.faulted, tt.linkRemoved

		if err := f.b.retireManagedRecords(tt.attempt, tt.expected); !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Errorf("%s: retired: %v", name, err)
		}

		if f.b.tunnels[registryNSA] != a || f.b.tunnels[registryNSB] != b || f.b.vpn.underlay[registryNSA] != recorded {
			t.Fatalf("%s: a record was dropped", name)
		}
	}

	a.faulted, a.linkRemoved = true, true

	if err := f.b.retireManagedRecords(a, recorded); err != nil || f.b.tunnels[registryNSA] != nil {
		t.Fatalf("a confirmed removal was not retired: %v", err)
	}

	if _, exists := f.b.vpn.underlay[registryNSA]; exists || f.b.tunnels[registryNSB] != b {
		t.Fatal("the wrong records were retired")
	}
}
