package agent

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestCombineRouteEgressObservations(t *testing.T) {
	start := time.Unix(1795500000, 0).UTC()
	generation := "tunnelgen_" + strings.Repeat("1", 32)
	entry := routeEntryObservation{
		generation: generation,
		startedAt:  start,
		finishedAt: start.Add(4 * time.Second),
		consensus: managedProbeConsensus{
			ipv4:       netip.MustParseAddr("8.8.8.8"),
			observedAt: start.Add(time.Second),
			sourceIDs:  []string{managedCloudflareSourceID, managedIdentSourceID},
		},
	}
	exit := ManagedMultiProbeObservation{
		TunnelGeneration: generation,
		IPv4:             netip.MustParseAddr("9.9.9.9"),
		StartedAt:        start.Add(5 * time.Second),
		ObservedAt:       start.Add(6 * time.Second),
		FinishedAt:       start.Add(8 * time.Second),
		Sources: []ManagedProbeSourceObservation{
			{Source: managedCloudflareSourceID},
			{Source: managedIdentSourceID},
		},
	}
	want := routeEgressObservation{
		generation: generation,
		entryIPv4:  entry.consensus.ipv4,
		exitIPv4:   exit.IPv4,
		observedAt: entry.consensus.observedAt,
	}
	if got, err := combineRouteEgressObservations(entry, exit); err != nil || got != want {
		t.Fatalf("combined observation = %+v, %v; want %+v", got, err, want)
	}

	t.Run("exact time and ordering boundaries", func(t *testing.T) {
		x := exit
		x.StartedAt = entry.finishedAt
		x.FinishedAt = start.Add(maxManagedVerificationSpan)
		x.ObservedAt = x.FinishedAt
		if got, err := combineRouteEgressObservations(entry, x); err != nil || got != want {
			t.Fatalf("valid boundary observation refused: %+v %v", got, err)
		}
	})
	t.Run("same egress", func(t *testing.T) {
		x := exit
		x.IPv4 = entry.consensus.ipv4
		got, err := combineRouteEgressObservations(entry, x)
		if !errors.Is(err, ErrRouteEgressNotDistinct) || got != (routeEgressObservation{}) {
			t.Fatalf("equal entry and exit addresses returned %+v %v", got, err)
		}
	})

	for name, mutate := range map[string]func(*routeEntryObservation, *ManagedMultiProbeObservation){
		"invalid generation": func(e *routeEntryObservation, x *ManagedMultiProbeObservation) {
			e.generation, x.TunnelGeneration = "invalid", "invalid"
		},
		"different generation": func(_ *routeEntryObservation, x *ManagedMultiProbeObservation) {
			x.TunnelGeneration = "tunnelgen_" + strings.Repeat("2", 32)
		},
		"private entry address": func(e *routeEntryObservation, _ *ManagedMultiProbeObservation) {
			e.consensus.ipv4 = netip.MustParseAddr("10.0.0.1")
		},
		"reserved exit address": func(_ *routeEntryObservation, x *ManagedMultiProbeObservation) {
			x.IPv4 = netip.MustParseAddr("203.0.113.1")
		},
		"missing entry source": func(e *routeEntryObservation, _ *ManagedMultiProbeObservation) {
			e.consensus.sourceIDs = e.consensus.sourceIDs[:1]
		},
		"missing exit source": func(_ *routeEntryObservation, x *ManagedMultiProbeObservation) {
			x.Sources = x.Sources[:1]
		},
		"verification exceeds shared time limit": func(_ *routeEntryObservation, x *ManagedMultiProbeObservation) {
			x.FinishedAt = start.Add(maxManagedVerificationSpan + time.Nanosecond)
		},
		"overlapping probe intervals": func(_ *routeEntryObservation, x *ManagedMultiProbeObservation) {
			x.StartedAt = entry.finishedAt.Add(-time.Nanosecond)
		},
		"entry observation before start": func(e *routeEntryObservation, _ *ManagedMultiProbeObservation) {
			e.consensus.observedAt = e.startedAt.Add(-time.Nanosecond)
		},
		"exit observation after finish": func(_ *routeEntryObservation, x *ManagedMultiProbeObservation) {
			x.ObservedAt = x.FinishedAt.Add(time.Nanosecond)
		},
		"entry finish before start": func(e *routeEntryObservation, _ *ManagedMultiProbeObservation) {
			e.finishedAt = e.startedAt.Add(-time.Second)
		},
		"missing entry start": func(e *routeEntryObservation, _ *ManagedMultiProbeObservation) {
			e.startedAt = time.Time{}
		},
		"missing exit sample time": func(_ *routeEntryObservation, x *ManagedMultiProbeObservation) {
			x.ObservedAt = time.Time{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, x := entry, exit
			mutate(&e, &x)
			got, err := combineRouteEgressObservations(e, x)
			if !errors.Is(err, ErrRouteEvidenceInvalid) || got != (routeEgressObservation{}) {
				t.Fatalf("invalid evidence returned %+v %v", got, err)
			}
		})
	}
}
