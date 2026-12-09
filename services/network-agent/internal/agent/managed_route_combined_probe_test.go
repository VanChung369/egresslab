package agent

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestCombinedRouteProbe(t *testing.T) {
	injected := errors.New("synthetic probe failure")
	for _, tt := range []struct {
		name            string
		wantErr         error
		entry, exit     int
		wantFaulted     bool
		wantEntryWindow bool
	}{
		{name: "success", entry: 2, exit: 2},
		{name: "same egress", wantErr: ErrRouteEgressNotDistinct, entry: 2, exit: 2, wantFaulted: true},
		{name: "entry disagreement", wantErr: ErrManagedProbeIPMismatch, entry: 2, wantFaulted: true},
		{name: "entry failure", wantErr: injected, entry: 1, wantFaulted: true},
		{name: "exit failure", wantErr: injected, entry: 2, exit: 1, wantFaulted: true},
		{name: "exit no answer", wantErr: ErrManagedProbeSourceUnavailable, entry: 2, exit: 1, wantFaulted: true},
		{name: "wrong generation", wantErr: ErrManagedTunnelGenerationMismatch},
		{name: "clock step between hops", wantErr: ErrManagedClockStepped, entry: 2, wantFaulted: true},
		{name: "clock step at exit start", wantErr: ErrManagedClockStepped, entry: 2, exit: 2, wantFaulted: true},
		{name: "shared deadline before exit", wantErr: ErrRouteEvidenceInvalid, entry: 2, wantFaulted: true},
		{name: "shared deadline before pin", wantErr: ErrRouteEvidenceInvalid, entry: 2, exit: 2, wantFaulted: true},
		{name: "cancel entry", wantErr: context.Canceled, entry: 1, wantFaulted: true},
		{name: "cancel exit", wantErr: context.Canceled, entry: 2, exit: 1, wantFaulted: true},
		{name: "entry cleanup uncertain", wantErr: ErrProbeCleanup, entry: 1, wantFaulted: true, wantEntryWindow: true},
		{name: "entry process remains", wantErr: ErrNetNSBusy, entry: 1, wantFaulted: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, k := connectedRoute(t)
			m := b.sealed.manager
			route := b.routes[routeLab]
			addEntryWindowReadback(t, b, k, route)
			for _, ns := range []string{routeHop, routeLab} {
				k.setHandshake(ns, "", 2*time.Second)
			}
			if tt.wantEntryWindow {
				k.failOn(routeHop+" nft delete rule", false, 1)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var entryCalls, exitCalls, clockReads int
			startedAt := time.Now().UTC().Truncate(time.Second)
			clockOffset, wallStep := time.Duration(0), time.Duration(0)
			b.multiProbe = &managedMultiProbeConfig{
				identPin: testManagedHTTPSources(t)[1].destination,
				clock: func() (time.Time, time.Duration) {
					// This checks the handoff as well as the windows. A competing window or topology
					// writer cannot acquire the lab here, even during the final pre-pin validation.
					if release, acquired := m.tryLockTrafficNamespace(routeLab); acquired {
						release()
						t.Fatal("combined attempt let go of the lab guard")
					}
					if m.mu.TryLock() {
						m.mu.Unlock()
						t.Fatal("combined attempt let go of the topology lock")
					}
					if route.exit.expectedIPv4.IsValid() {
						t.Fatal("exit pinned before combined evidence was validated")
					}
					clockReads++
					// Reads 5 and 6 are the handoff and the exit's initial read. Read 10 is the
					// final budget and clock check immediately before accepting the exit pin.
					switch {
					case tt.name == "clock step between hops" && clockReads == 5,
						tt.name == "clock step at exit start" && clockReads == 6:
						wallStep = 2 * time.Second
					case tt.name == "shared deadline before exit" && clockReads == 5,
						tt.name == "shared deadline before pin" && clockReads == 10:
						clockOffset = maxManagedVerificationSpan + time.Second
					}
					elapsed := clockOffset + time.Duration(clockReads-1)*time.Millisecond
					return startedAt.Add(elapsed + wallStep), elapsed
				},
				entryRun: func(_ context.Context, ns string, source managedProbeHTTPSource) ([]byte, error) {
					entryCalls++
					if ns != routeHop || k.windows[routeHop] == nil || k.windows[routeLab] != nil {
						t.Fatal("entry worker ran outside its window")
					}
					if tt.name == "entry failure" {
						return nil, injected
					}
					if tt.name == "cancel entry" {
						cancel()
					}
					if tt.name == "entry process remains" {
						k.pids = map[string]string{routeHop: "2468\n"}
					}
					ip := "8.8.8.8"
					if tt.name == "same egress" || (tt.name == "entry disagreement" && entryCalls == 2) {
						ip = routeEgressIP
					}
					return syntheticSourceBody(source, ip), nil
				},
				run: func(_ context.Context, ns string, source managedProbeHTTPSource) ([]byte, error) {
					exitCalls++
					if ns != routeLab || entryCalls != 2 || k.windows[routeHop] != nil || k.windows[routeLab] == nil {
						t.Fatal("exit worker ran out of order or outside its window")
					}
					if tt.name == "exit failure" {
						return nil, injected
					}
					if tt.name == "exit no answer" {
						return nil, ErrManagedProbeNoAnswer
					}
					if tt.name == "cancel exit" {
						cancel()
					}
					return syntheticSourceBody(source, routeEgressIP), nil
				},
			}
			generation := route.generation
			if tt.name == "wrong generation" {
				generation = "invalid"
			}
			result, err := b.probeRouteEgress(ctx, routeLab, generation)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("got error %v, want %v", err, tt.wantErr)
			}
			if entryCalls != tt.entry || exitCalls != tt.exit {
				t.Fatalf("unexpected worker calls: entry=%d exit=%d", entryCalls, exitCalls)
			}
			if k.windows[routeLab] != nil || (k.windows[routeHop] != nil) != tt.wantEntryWindow {
				t.Fatal("unexpected final firewall window state")
			}
			if route.entry.expectedIPv4.IsValid() || route.entry.faulted != tt.wantFaulted || route.exit.faulted != tt.wantFaulted {
				t.Fatal("incorrect entry pin or route fault state")
			}
			if tt.wantErr != nil {
				if !reflect.DeepEqual(result, routeEgressObservation{}) || route.exit.expectedIPv4.IsValid() {
					t.Fatal("failed attempt returned evidence or pinned exit IP")
				}
				return
			}
			if result.generation != generation || result.entry.IPv4.String() != "8.8.8.8" || result.exit.IPv4.String() != routeEgressIP ||
				!result.observedAt.Equal(startedAt.Add(time.Millisecond)) || route.exit.expectedIPv4 != result.exit.IPv4 {
				t.Fatalf("invalid combined evidence or exit pin: %+v", result)
			}
			for _, hop := range []ManagedMultiProbeObservation{result.entry, result.exit} {
				if hop.TunnelGeneration != generation || hop.HandshakeAt.IsZero() || len(hop.Sources) != 2 ||
					hop.Sources[0].Source != managedCloudflareSourceID || hop.Sources[1].Source != managedIdentSourceID ||
					hop.Sources[1].DestinationIPv4 != b.multiProbe.identPin || !hop.Sources[0].ObservedAt.Equal(hop.ObservedAt) {
					t.Fatalf("incomplete hop evidence: %+v", hop)
				}
			}
		})
	}
}

func addEntryWindowReadback(t *testing.T, b *ManagedTunnelBackend, k *routeKernel, route *managedRoute) {
	t.Helper()
	firewall := b.sealed.firewall
	list := firewall.list
	firewall.list = func(ctx context.Context, ns string) ([]byte, error) {
		data, err := list(ctx, ns)
		if err != nil || ns != route.hop {
			return data, err
		}
		k.mu.Lock()
		_, active := k.windows[ns]
		packets := k.crossed
		k.mu.Unlock()
		if !active {
			return data, nil
		}
		return addHopPermitsToProbeCapture(t, data, route.permits, packets), nil
	}
}
