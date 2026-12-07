package agent

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestHopProbeWindowLifecycle(t *testing.T) {
	injected := errors.New("synthetic operation failure")
	for _, tt := range []struct {
		name                  string
		wantErr               error
		wantProbe, wantClose  int
		wantDrift, wantWindow bool
	}{
		{name: "success", wantProbe: 1, wantClose: 1},
		{name: "open failed before apply", wantErr: injected},
		{name: "open failed after apply", wantErr: injected, wantClose: 1},
		{name: "callback failure", wantErr: injected, wantProbe: 1, wantClose: 1},
		{name: "cancelled callback", wantErr: context.Canceled, wantProbe: 1, wantClose: 1},
		{name: "cancelled during cleanup", wantErr: context.Canceled, wantProbe: 1, wantClose: 1},
		{name: "cleanup failed before apply", wantErr: ErrProbeCleanup, wantProbe: 1, wantClose: 1, wantDrift: true, wantWindow: true},
		{name: "cleanup failed after apply", wantProbe: 1, wantClose: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, _, hop := hopPermitFixture(t)
			f := b.firewall
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			destination, closed, window := hopProbeWindowFixture(t)
			current := closed
			var openCalls, closeCalls, probeCalls int
			f.list = func(ctx context.Context, namespace string) ([]byte, error) {
				if namespace != hop {
					t.Fatal("unexpected namespace read")
				}
				return current, ctx.Err()
			}
			f.run = func(ctx context.Context, namespace, script string, checkOnly bool) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if namespace != hop {
					t.Fatal("unexpected namespace mutation")
				}
				if checkOnly {
					return nil
				}
				switch script {
				case managedProbeRules():
					openCalls++
					if !strings.Contains(script, "timeout 30s") {
						t.Fatal("missing kernel timeout")
					}
					if tt.name == "open failed before apply" {
						return injected
					}
					current = window
					if tt.name == "open failed after apply" {
						return injected
					}
				case hopProbeWindowDeleteScript:
					closeCalls++
					if tt.name == "cleanup failed before apply" {
						return injected
					}
					current = closed
					if tt.name == "cleanup failed after apply" {
						return injected
					}
					if tt.name == "cancelled during cleanup" {
						cancel()
					}
				default:
					t.Fatalf("unexpected script: %s", script)
				}
				return nil
			}

			b.manager.mu.Lock()
			defer b.manager.mu.Unlock()
			baseline, applied := f.baseline[hop], len(f.applied[hop])
			err := f.withHopProbeWindowLocked(ctx, hop, testPermits, destination, func(probeCtx context.Context) error {
				probeCalls++
				if deadline, ok := probeCtx.Deadline(); !ok || time.Until(deadline) > probeExecutionTimeout {
					t.Fatal("callback has no bounded deadline")
				}
				if !bytes.Equal(current, window) {
					t.Fatal("callback ran outside the window")
				}
				// The exit's counter may grow while the window is active.
				current = bytes.Replace(current, []byte(`"packets":3`), []byte(`"packets":4`), 1)
				if tt.name == "callback failure" {
					return injected
				}
				if tt.name == "cancelled callback" {
					cancel()
				}
				return nil
			})
			if !errors.Is(err, tt.wantErr) || f.isDrifted(hop) != tt.wantDrift {
				t.Fatalf("unexpected result or drift: %v, %t", err, f.isDrifted(hop))
			}
			if openCalls != 1 || probeCalls != tt.wantProbe || closeCalls != tt.wantClose {
				t.Fatalf("open=%d probe=%d close=%d", openCalls, probeCalls, closeCalls)
			}
			if (!bytes.Equal(current, closed)) != tt.wantWindow {
				t.Fatal("unexpected window state after cleanup")
			}
			if f.baseline[hop] != baseline || len(f.applied[hop]) != applied {
				t.Fatal("temporary rules changed the session baseline")
			}
		})
	}
}

const hopProbeWindowDeleteScript = "delete rule inet egresslab_lab input handle 17\n" +
	"delete rule inet egresslab_lab output handle 16\n" +
	"delete set inet egresslab_lab egresslab_probe4\n"

func hopProbeWindowFixture(t *testing.T) (netip.Addr, []byte, []byte) {
	t.Helper()
	destination := netip.MustParseAddr(managedProbeIP)
	window := hopProbePolicyFixture(t, "nft-lab-probe-window.json")
	closed, _, err := stripTimedWindow(window, managedProbeSet, expectedProbeRules, func(raw []byte) error {
		return verifyManagedProbeSetFor(raw, true, destination)
	})
	if err != nil {
		t.Fatal(err)
	}
	return destination, closed, window
}

func TestHopProbeWindowRefusedBeforeMutation(t *testing.T) {
	for _, mode := range []string{"pre-cancelled", "foreign namespace", "replaced namespace", "invalid destination", "already drifted", "invalid policy", "busy namespace"} {
		t.Run(mode, func(t *testing.T) {
			b, _, hop := hopPermitFixture(t)
			f := b.firewall
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			destination := netip.MustParseAddr(managedProbeIP)
			b.manager.mu.Lock()
			defer b.manager.mu.Unlock()
			if err := f.installHopPermitsLocked(ctx, hop, testPermits); err != nil {
				t.Fatal(err)
			}
			f.run = func(context.Context, string, string, bool) error {
				t.Fatal("refused probe attempted a firewall change")
				return nil
			}
			switch mode {
			case "pre-cancelled":
				cancel()
			case "foreign namespace":
				hop = "egresslab-hop-ffffffffffffffff"
			case "replaced namespace":
				fakeIdentityOf(b.manager).replace(hop, true)
			case "invalid destination":
				destination = netip.MustParseAddr("10.0.0.1")
			case "already drifted":
				f.markDrifted(hop)
			case "invalid policy":
				f.list = func(context.Context, string) ([]byte, error) { return []byte(`{"nftables":[]}`), nil }
			case "busy namespace":
				b.manager.listMembers = func(context.Context, string, netnsIdentity) (bool, error) { return true, nil }
			}
			if err := f.withHopProbeWindowLocked(ctx, hop, testPermits, destination, func(context.Context) error {
				t.Fatal("refused probe reached its callback")
				return nil
			}); err == nil {
				t.Fatal("invalid probe accepted")
			}
		})
	}
}

func TestHopProbeWindowRejectsDriftAndRemainingProcesses(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		wantErr              error
		wantProbe, wantClose int
		wantCleanupErr       bool
	}{
		{name: "open readback expired", wantErr: ErrFirewallDrift, wantClose: 1},
		{name: "expired during callback", wantErr: ErrFirewallDrift, wantProbe: 1, wantClose: 1},
		{name: "exit handle changed at open", wantErr: ErrHopProbePolicy, wantCleanupErr: true},
		{name: "exit handle replaced", wantErr: ErrHopProbePolicy, wantProbe: 1, wantCleanupErr: true},
		{name: "probe handle replaced", wantErr: ErrHopProbePolicy, wantProbe: 1, wantCleanupErr: true},
		{name: "namespace replaced", wantErr: ErrNetNSStateUncertain, wantProbe: 1, wantCleanupErr: true},
		{name: "process left running", wantErr: ErrNetNSBusy, wantProbe: 1, wantClose: 1, wantCleanupErr: true},
		{name: "exit handle changed at close", wantErr: ErrHopProbePolicy, wantProbe: 1, wantClose: 1, wantCleanupErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, _, hop := hopPermitFixture(t)
			f := b.firewall
			destination, closed, window := hopProbeWindowFixture(t)
			expired := hopProbePolicyFixture(t, "nft-lab-probe-expired.json")
			current := closed
			var probeCalls, closeCalls int
			f.list = func(context.Context, string) ([]byte, error) { return current, nil }
			f.run = func(_ context.Context, _, script string, checkOnly bool) error {
				if checkOnly {
					return nil
				}
				switch script {
				case managedProbeRules():
					current = window
					if tt.name == "open readback expired" {
						current = expired
					}
					if tt.name == "exit handle changed at open" {
						current = bytes.Replace(current, []byte(`"handle":40`), []byte(`"handle":90`), 1)
					}
				case hopProbeWindowDeleteScript:
					closeCalls++
					current = closed
					if tt.name == "exit handle changed at close" {
						current = bytes.Replace(current, []byte(`"handle":40`), []byte(`"handle":90`), 1)
					}
				default:
					t.Fatalf("unexpected script: %s", script)
				}
				return nil
			}
			b.manager.mu.Lock()
			defer b.manager.mu.Unlock()
			err := f.withHopProbeWindowLocked(context.Background(), hop, testPermits, destination, func(context.Context) error {
				probeCalls++
				switch tt.name {
				case "expired during callback":
					current = expired
				case "exit handle replaced":
					current = bytes.Replace(current, []byte(`"handle":40`), []byte(`"handle":90`), 1)
				case "probe handle replaced":
					current = bytes.Replace(current, []byte(`"handle":17`), []byte(`"handle":91`), 1)
				case "namespace replaced":
					fakeIdentityOf(b.manager).replace(hop, true)
				case "process left running":
					b.manager.listMembers = func(context.Context, string, netnsIdentity) (bool, error) { return true, nil }
				}
				return nil
			})
			if !errors.Is(err, tt.wantErr) || errors.Is(err, ErrProbeCleanup) != tt.wantCleanupErr || !f.isDrifted(hop) {
				t.Fatalf("unexpected result or drift: %v, %t", err, f.isDrifted(hop))
			}
			if probeCalls != tt.wantProbe || closeCalls != tt.wantClose {
				t.Fatalf("probe=%d close=%d", probeCalls, closeCalls)
			}
		})
	}
}
