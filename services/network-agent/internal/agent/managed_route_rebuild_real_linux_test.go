//go:build linux

package agent

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"testing"
	"time"
)

type kernelRebuildRoute struct {
	lab, hop, generation string
	labID, hopID         netnsIdentity
}

func testManagedRouteKernelRebuild(t *testing.T, ctx context.Context, b *ManagedTunnelBackend, entryStage, exitStage string) {
	t.Helper()
	manager := b.sealed.manager
	var cleanupLab string
	t.Cleanup(func() {
		if cleanupLab == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := b.CleanupStage(ctx, cleanupLab); err != nil {
			t.Errorf("cleanup rebuilt route: %v", err)
			return
		}
		if err := b.sealed.Delete(ctx, cleanupLab); err != nil {
			t.Errorf("delete rebuilt lab: %v", err)
		}
	})
	newRoute := func() kernelRebuildRoute {
		t.Helper()
		lab, err := b.sealed.Create(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cleanupLab = lab
		if err := b.sealed.Seal(ctx, lab); err != nil {
			t.Fatal(err)
		}
		if err := b.ConnectRouteStage(ctx, vaultProfileA, lab, entryStage, exitStage); err != nil {
			t.Fatal(err)
		}
		requireRouteKernelHandshake(t, ctx, b, lab)

		manager.mu.Lock()
		defer manager.mu.Unlock()
		route := b.trackedRoute(lab)
		if route == nil || !route.complete {
			t.Fatal("both hops were not configured")
		}
		checkMarker := func(name string) netnsIdentity {
			t.Helper()
			id, tracked := manager.ids[name]
			marker, found, err := manager.markers.read(name)
			if err != nil || !found || !tracked || !id.valid() || marker.Identity == nil || *marker.Identity != id {
				t.Fatalf("missing owned namespace identity for %s: %v", name, err)
			}
			return id
		}
		return kernelRebuildRoute{lab: lab, hop: route.hop, generation: route.generation,
			labID: checkMarker(lab), hopID: checkMarker(route.hop)}
	}

	var active kernelRebuildRoute
	entryIP := "8.8.8.8"
	entryCalls, exitCalls := 0, 0
	oldConfig := b.multiProbe
	t.Cleanup(func() { b.multiProbe = oldConfig })
	sources := testManagedHTTPSources(t)
	b.multiProbe = &managedMultiProbeConfig{
		identPin: sources[1].destination,
		entryRun: func(ctx context.Context, ns string, source managedProbeHTTPSource) ([]byte, error) {
			entryCalls++
			if ns != active.hop {
				return nil, ErrNetNSStateUncertain
			}
			return syntheticSourceBody(source, entryIP), ctx.Err()
		},
		run: func(ctx context.Context, ns string, source managedProbeHTTPSource) ([]byte, error) {
			exitCalls++
			if ns != active.lab {
				return nil, ErrNetNSStateUncertain
			}
			return syntheticSourceBody(source, routeEgressIP), ctx.Err()
		},
	}
	verify := func() {
		t.Helper()
		entry, exit, err := b.ProbeConfiguredRouteForGeneration(ctx, active.lab, active.generation)
		if err != nil || entry.TunnelGeneration != active.generation || exit.TunnelGeneration != active.generation ||
			entry.IPv4.String() != entryIP || exit.IPv4.String() != routeEgressIP ||
			len(entry.Sources) != 2 || len(exit.Sources) != 2 || exit.StartedAt.Before(entry.FinishedAt) {
			t.Fatalf("combined evidence for new route: %v", err)
		}
	}

	a := newRoute()
	active = a
	verify()

	if err := withNamespaceHandle(a.hop, func(file *os.File) error {
		id, err := handleIdentity(int(file.Fd()))
		if err != nil || !a.hopID.same(id, false) {
			t.Fatalf("opened the wrong old hop namespace: %v", err)
		}
		if err := b.CleanupStage(ctx, a.lab); !errors.Is(err, ErrNetNSStateUncertain) || b.trackedRoute(a.lab) == nil {
			t.Fatalf("old route retired while its hop descriptor was held: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		err := b.CleanupStage(ctx, a.lab)
		if err != nil && !errors.Is(err, ErrNetNSStateUncertain) {
			t.Fatalf("confirm old route retirement: %v", err)
		}
		return err == nil
	}, "retirement after the old hop descriptor closed")
	if b.trackedRoute(a.lab) != nil {
		t.Fatal("old route still tracked after retirement")
	}
	if err := b.sealed.Delete(ctx, a.lab); err != nil {
		t.Fatal(err)
	}
	cleanupLab = ""
	for _, name := range []string{a.hop, a.lab} {
		if _, found, err := manager.markers.read(name); err != nil || found {
			t.Fatalf("retired namespace %s retained an ownership marker: %v", name, err)
		}
	}

	active = newRoute()
	if active.lab == a.lab || active.hop == a.hop || active.generation == a.generation ||
		active.labID.Token == a.labID.Token || active.hopID.Token == a.hopID.Token {
		t.Fatal("rebuilt route reused the previous namespace identity or generation")
	}
	entryIP = "4.2.2.1"
	verify()

	if _, _, err := b.ProbeConfiguredRouteForGeneration(ctx, active.lab, a.generation); !errors.Is(err, ErrManagedTunnelGenerationMismatch) {
		t.Fatalf("old generation authorized a probe of the new route: %v", err)
	}
	pin := netip.MustParseAddr(routeEgressIP)
	if _, err := b.ProbeMonitoredRouteExit(ctx, active.lab, a.generation, pin, nil); !errors.Is(err, ErrManagedTunnelGenerationMismatch) {
		t.Fatalf("old generation authorized a monitor of the new route: %v", err)
	}
	if err := b.WithTrafficWindow(ctx, active.lab, a.generation, pin, trafficCaptureUID, time.Now().Add(time.Minute),
		func(context.Context) error {
			t.Fatal("old generation opened a traffic window")
			return nil
		}); !errors.Is(err, ErrManagedTunnelUncertain) {
		t.Fatalf("wrong stale traffic refusal: %v", err)
	}
	if entryCalls != 4 || exitCalls != 4 {
		t.Fatalf("unexpected worker calls across two generations: entry %d exit %d", entryCalls, exitCalls)
	}
	t.Log("rebuilt both hops with new owned namespaces and verified fresh combined evidence")
}
