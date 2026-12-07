package agent

import (
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCombineRouteEgressObservations(t *testing.T) {
	start := time.Unix(1795500000, 0).UTC()
	generation := "tunnelgen_" + strings.Repeat("1", 32)
	entry := ManagedMultiProbeObservation{
		TunnelGeneration: generation,
		IPv4:             netip.MustParseAddr("8.8.8.8"),
		StartedAt:        start,
		ObservedAt:       start.Add(time.Second),
		FinishedAt:       start.Add(4 * time.Second),
		Sources: []ManagedProbeSourceObservation{
			{Source: managedCloudflareSourceID},
			{Source: managedIdentSourceID},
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
		entry:      entry,
		exit:       exit,
		observedAt: entry.ObservedAt,
	}
	if got, err := combineRouteEgressObservations(entry, exit); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("combined observation = %+v, %v; want %+v", got, err, want)
	}

	t.Run("exact time and ordering boundaries", func(t *testing.T) {
		x := exit
		x.StartedAt = entry.FinishedAt
		x.FinishedAt = start.Add(maxManagedVerificationSpan)
		x.ObservedAt = x.FinishedAt
		want := want
		want.exit = x
		if got, err := combineRouteEgressObservations(entry, x); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("valid boundary observation refused: %+v %v", got, err)
		}
	})
	t.Run("same egress", func(t *testing.T) {
		x := exit
		x.IPv4 = entry.IPv4
		got, err := combineRouteEgressObservations(entry, x)
		if !errors.Is(err, ErrRouteEgressNotDistinct) || !reflect.DeepEqual(got, routeEgressObservation{}) {
			t.Fatalf("equal entry and exit addresses returned %+v %v", got, err)
		}
	})

	for name, mutate := range map[string]func(*ManagedMultiProbeObservation, *ManagedMultiProbeObservation){
		"invalid generation": func(e *ManagedMultiProbeObservation, x *ManagedMultiProbeObservation) {
			e.TunnelGeneration, x.TunnelGeneration = "invalid", "invalid"
		},
		"different generation": func(_ *ManagedMultiProbeObservation, x *ManagedMultiProbeObservation) {
			x.TunnelGeneration = "tunnelgen_" + strings.Repeat("2", 32)
		},
		"private entry address": func(e *ManagedMultiProbeObservation, _ *ManagedMultiProbeObservation) {
			e.IPv4 = netip.MustParseAddr("10.0.0.1")
		},
		"reserved exit address": func(_ *ManagedMultiProbeObservation, x *ManagedMultiProbeObservation) {
			x.IPv4 = netip.MustParseAddr("203.0.113.1")
		},
		"missing entry source": func(e *ManagedMultiProbeObservation, _ *ManagedMultiProbeObservation) {
			e.Sources = e.Sources[:1]
		},
		"missing exit source": func(_ *ManagedMultiProbeObservation, x *ManagedMultiProbeObservation) {
			x.Sources = x.Sources[:1]
		},
		"verification exceeds shared time limit": func(_ *ManagedMultiProbeObservation, x *ManagedMultiProbeObservation) {
			x.FinishedAt = start.Add(maxManagedVerificationSpan + time.Nanosecond)
		},
		"overlapping probe intervals": func(_ *ManagedMultiProbeObservation, x *ManagedMultiProbeObservation) {
			x.StartedAt = entry.FinishedAt.Add(-time.Nanosecond)
		},
		"entry observation before start": func(e *ManagedMultiProbeObservation, _ *ManagedMultiProbeObservation) {
			e.ObservedAt = e.StartedAt.Add(-time.Nanosecond)
		},
		"exit observation after finish": func(_ *ManagedMultiProbeObservation, x *ManagedMultiProbeObservation) {
			x.ObservedAt = x.FinishedAt.Add(time.Nanosecond)
		},
		"entry finish before start": func(e *ManagedMultiProbeObservation, _ *ManagedMultiProbeObservation) {
			e.FinishedAt = e.StartedAt.Add(-time.Second)
		},
		"missing entry start": func(e *ManagedMultiProbeObservation, _ *ManagedMultiProbeObservation) {
			e.StartedAt = time.Time{}
		},
		"missing exit sample time": func(_ *ManagedMultiProbeObservation, x *ManagedMultiProbeObservation) {
			x.ObservedAt = time.Time{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, x := entry, exit
			mutate(&e, &x)
			got, err := combineRouteEgressObservations(e, x)
			if !errors.Is(err, ErrRouteEvidenceInvalid) || !reflect.DeepEqual(got, routeEgressObservation{}) {
				t.Fatalf("invalid evidence returned %+v %v", got, err)
			}
		})
	}
}
