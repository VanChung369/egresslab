package agent

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"
)

func TestRouteUnexpectedLinkDisappearance(t *testing.T) {
	for _, tt := range []struct {
		name                      string
		entryMissing, exitMissing bool
	}{
		{name: "entry missing", entryMissing: true},
		{name: "exit missing", exitMissing: true},
		{name: "both missing", entryMissing: true, exitMissing: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			b, k := connectedRoute(t)
			r := b.routes[routeLab]
			generation := r.generation
			entryMark, exitMark := r.entry.mark, r.exit.mark
			entryGuard, exitGuard := k.tables[r.entry.table], k.tables[r.dropTable]
			pin := netip.MustParseAddr(routeEgressIP)
			r.exit.expectedIPv4 = pin

			// First prove that the fixture can open a window for this generation and pin.
			if err := b.WithTrafficWindow(ctx, routeLab, generation, pin, trafficCaptureUID,
				time.Now().Add(time.Minute), func(context.Context) error { return k.inLabWindow(nil) }); err != nil {
				t.Fatalf("healthy route refused traffic: %v", err)
			}
			opened := k.opened[routeLab]

			k.links = slices.DeleteFunc(k.links, func(link *routeLink) bool {
				return (tt.entryMissing && link.ns == routeHop) || (tt.exitMissing && link.ns == routeLab)
			})

			for attempt := 1; attempt <= 3; attempt++ {
				if err := b.CleanupStage(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) {
					t.Fatalf("attempt %d: expected quarantine: %v", attempt, err)
				}
				if b.routes[routeLab] != r || r.generation != generation ||
					b.tunnels[routeHop] != r.entry || r.entry.generation != generation ||
					b.tunnels[routeLab] != r.exit || r.exit.generation != generation {
					t.Fatal("quarantined generation or hops were forgotten")
				}
				if !r.entry.faulted || !r.exit.faulted {
					t.Fatal("both hops must remain faulted")
				}
				// Cleanup may retire the still-present exit before discovering a vanished entry.
				// The guard of each unproven socket must keep its exact rules.
				if !r.entry.linkRemoved && (entryGuard == "" || k.tables[r.entry.table] != entryGuard) {
					t.Fatal("entry guard changed without retirement proof")
				}
				if !r.exit.linkRemoved && (exitGuard == "" || k.tables[r.dropTable] != exitGuard) {
					t.Fatal("exit guard changed without retirement proof")
				}
				if tt.entryMissing && (r.entry.linkRemoved || r.entry.deleteIssued) {
					t.Fatal("missing entry treated as deleted by the helper")
				}
				if tt.exitMissing && (r.exit.linkRemoved || r.exit.deleteIssued) {
					t.Fatal("missing exit treated as deleted by the helper")
				}

				m := b.sealed.manager
				m.mu.RLock()
				entryTracked := b.markTrackedLocked(entryMark)
				exitTracked := b.markTrackedLocked(exitMark)
				m.mu.RUnlock()
				if !entryTracked || !exitTracked {
					t.Fatal("quarantined mark became reusable")
				}
				if err := b.VerifyConfigured(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) {
					t.Fatalf("faulted route verified: %v", err)
				}
				requireRouteTrafficRefused(t, b, generation, pin)
				if len(k.windows) != 0 || k.opened[routeLab] != opened {
					t.Fatal("quarantined route opened a traffic window")
				}
			}
		})
	}
}

func requireRouteTrafficRefused(t *testing.T, b *ManagedTunnelBackend, generation string, pin netip.Addr) {
	t.Helper()
	called := false
	err := b.WithTrafficWindow(context.Background(), routeLab, generation, pin, trafficCaptureUID,
		time.Now().Add(time.Minute), func(context.Context) error {
			called = true
			return nil
		})
	if !errors.Is(err, ErrManagedTunnelUncertain) || called {
		t.Fatalf("expected traffic refusal, callback ran %t: %v", called, err)
	}
}

func TestRouteObservationDoesNotAuthorizeRetirement(t *testing.T) {
	ctx := context.Background()
	b, k := connectedRoute(t)
	m := b.sealed.manager
	r := b.routes[routeLab]
	record := routeSocketRecord{
		Generation:   r.generation,
		BootID:       "12345678-1234-1234-1234-123456789abc",
		Lab:          r.lab,
		Hop:          r.hop,
		RootIdentity: socketNamespaceInode{Dev: 4, Ino: 100},
		LabIdentity:  m.ids[r.lab],
		HopIdentity:  m.ids[r.hop],
		EntryPort:    41001,
		ExitPort:     41002,
	}
	if err := m.markers.persistSocketObservation(ctx, record); err != nil {
		t.Fatal(err)
	}
	marker, found, err := m.markers.read(r.lab)
	if err != nil || !found || marker.Version != routeSocketMarkerVersion ||
		marker.SocketObservation == nil || *marker.SocketObservation != record {
		t.Fatalf("read observation marker: %v", err)
	}

	dropGuard := k.tables[r.dropTable]
	k.links = slices.DeleteFunc(k.links, func(link *routeLink) bool { return link.ns == routeLab })
	for attempt := 1; attempt <= 3; attempt++ {
		if err := b.CleanupStage(ctx, routeLab); !errors.Is(err, ErrManagedTunnelUncertain) {
			t.Fatalf("attempt %d: observation authorized cleanup: %v", attempt, err)
		}
		if r.exit.linkRemoved || b.routes[routeLab] != r || r.generation != record.Generation {
			t.Fatal("diagnostic observation changed retirement state")
		}
		if dropGuard == "" || k.tables[r.dropTable] != dropGuard {
			t.Fatal("exit drop guard changed")
		}
		saved, found, err := m.markers.read(r.lab)
		if err != nil || !found || !marker.sameRecord(saved) {
			t.Fatalf("quarantined marker changed: %v", err)
		}
	}

	// Simulate a new helper with no in-memory routes, the same kernel resources and an old marker.
	restarted := k.backend(t)
	markers := restarted.sealed.manager.markers
	markers.dir, markers.pid, markers.start = m.markers.dir, m.markers.pid+1, "s2"
	restarted.sealed.recovery.env.alive = func(pid int, start string) bool {
		return pid == markers.pid && start == markers.start
	}
	if err := restarted.Preflight(ctx); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("expected recovery to block activation after restart: %v", err)
	}
	if err := restarted.VerifyConfigured(ctx, routeLab); !errors.Is(err, ErrNoManagedTunnel) {
		t.Fatalf("stale marker restored a route: %v", err)
	}
	requireRouteTrafficRefused(t, restarted, record.Generation, netip.MustParseAddr(routeEgressIP))
	if restarted.trackedRoute(routeLab) != nil || len(k.windows) != 0 || len(k.commands) != 0 {
		t.Fatal("stale marker changed the restarted backend or kernel")
	}
}

func TestRouteReplacementNamespaceStaysUntouched(t *testing.T) {
	for _, namespace := range []string{routeLab, routeHop} {
		t.Run(namespace, func(t *testing.T) {
			ctx := context.Background()
			b, k, id := retirableRoute(t)
			route := b.routes[routeLab]
			id.pin(namespace, true)
			id.replace(namespace, false)
			replacement, err := id.identify(ctx, namespace, true)
			if err != nil {
				t.Fatal(err)
			}
			k.links = slices.DeleteFunc(k.links, func(link *routeLink) bool { return link.ns == namespace })
			foreign := &routeLink{ns: namespace, name: labWGInterface, index: 99}
			k.links = append(k.links, foreign)
			k.onInventory = func(name string) {
				if name == namespace {
					t.Fatal("cleanup inspected a link in the replacement namespace")
				}
			}

			requireRouteKept(t, b, k, b.CleanupStage(ctx, routeLab))
			id.unpinAll()
			guard := route.dropTable
			if namespace == routeHop {
				guard = route.entry.table
			}
			for range 2 {
				requireQuarantined(t, b, k, b.CleanupStage(ctx, routeLab), guard)
			}
			current, err := id.identify(ctx, namespace, true)
			if err != nil || current != replacement || k.ran("netns delete "+namespace) ||
				k.find(namespace, labWGInterface) != foreign || b.routes[routeLab] != route {
				t.Fatalf("cleanup changed replacement namespace or lost its quarantined route: %v", err)
			}
		})
	}
}
