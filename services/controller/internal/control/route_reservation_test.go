//go:build windows || linux || darwin

package control

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"time"
)

func testRouteReservationAdmission(t testing.TB, number int, entryIP, exitIP string, base time.Time) candidateAdmission {
	t.Helper()
	numbers := testLeaseNumbers{profile: number, runtime: number, helper: number, namespace: number, generation: number}
	return testRouteReservationAdmissionForNumbers(t, numbers, entryIP, exitIP, base)
}

func testRouteReservationAdmissionForNumbers(t testing.TB, numbers testLeaseNumbers, entryIP, exitIP string,
	base time.Time,
) candidateAdmission {
	t.Helper()
	a := testLeaseAdmission(t, numbers, exitIP, base)
	a.profile.Route = RouteDefinition{Topology: TopologyDoubleHop, Transport: TransportDirect}
	a.helper.Interface = LabRouteProbeInterface
	a.lab.Topology = TopologyDoubleHop
	a.target.Topology, a.target.Policy = TopologyDoubleHop, LabRouteProbeOp
	signer := newSeedSigner()
	token, err := mintPermitRouteProbe(signer, a.profile, a.binding, a.helper, a.lab, a.target, base)
	if err != nil {
		t.Fatal(err)
	}
	entry, exit := routeTestHop(a.probe, netip.MustParseAddr(entryIP), base.Add(time.Second)),
		routeTestHop(a.probe, a.probe.IPv4, base.Add(4*time.Second))
	a.routeProbe = &LabRouteProbeInfo{
		ProfileID: a.profile.ID, Namespace: a.binding.Namespace, Topology: TopologyDoubleHop,
		TunnelGeneration: a.target.TunnelGeneration, AttemptNonce: token.Claims.Nonce,
		Entry: entry, Exit: exit, ObservedAt: entry.ObservedAt,
	}
	a.probe, a.probeCapability = LabMultiProbeInfo{}, token
	a.reserveCapability, err = mintReserveEgressCandidate(signer, a, a.reserveSentAt)
	if err != nil {
		t.Fatal(err)
	}
	a.receipt.LabMultiProbeTarget = a.target
	a.receipt.EvidenceNonce = token.Claims.Nonce
	a.receipt.ReservationNonce = a.reserveCapability.Claims.Nonce
	a.receipt.ObservedAt = entry.ObservedAt
	return a
}

func routeTestHop(probe LabMultiProbeInfo, ip netip.Addr, start time.Time) LabRouteHopObservation {
	sources := slices.Clone(probe.Sources)
	for i := range sources {
		sources[i].IPv4 = ip
		sources[i].ObservedAt = start.Add(time.Duration(i) * time.Second)
	}
	return LabRouteHopObservation{
		TunnelGeneration: probe.TunnelGeneration, IPv4: ip,
		StartedAt: start, ObservedAt: start, FinishedAt: start.Add(2 * time.Second),
		HandshakeAt: start.Add(-time.Second), Sources: sources,
	}
}

func TestRouteReservationAdmissionEvidence(t *testing.T) {
	base := reservationTestBase
	for name, mutate := range map[string]func(*candidateAdmission){
		"entry address in receipt":  func(a *candidateAdmission) { a.receipt.IPv4 = a.routeProbe.Entry.IPv4 },
		"exit timestamp in receipt": func(a *candidateAdmission) { a.receipt.ObservedAt = a.routeProbe.Exit.ObservedAt },
		"equal addresses": func(a *candidateAdmission) {
			a.routeProbe.Exit.IPv4 = a.routeProbe.Entry.IPv4
			for i := range a.routeProbe.Exit.Sources {
				a.routeProbe.Exit.Sources[i].IPv4 = a.routeProbe.Entry.IPv4
			}
		},
		"missing entry source":    func(a *candidateAdmission) { a.routeProbe.Entry.Sources = a.routeProbe.Entry.Sources[:1] },
		"foreign exit generation": func(a *candidateAdmission) { a.routeProbe.Exit.TunnelGeneration = testLabGenerationB },
		"wrong pin": func(a *candidateAdmission) {
			a.routeProbe.Exit.Sources[1].DestinationIPv4 = netip.MustParseAddr("9.9.9.10")
		},
		"changed reservation operation": func(a *candidateAdmission) { a.reserveCapability.Claims.Intent.Operation = LabReserveEgressCandidateOp },
		"V2 target":                     func(a *candidateAdmission) { a.target.Policy = LabMultiProbeV2Op },
		"interface 3":                   func(a *candidateAdmission) { a.helper.Interface = LabRouteInterface },
	} {
		t.Run(name, func(t *testing.T) {
			a := testRouteReservationAdmission(t, 1, "8.8.8.8", "8.8.4.4", base)
			mutate(&a)
			if _, err := validateCandidateAdmission(a, base.Add(11*time.Second)); !errors.Is(err, ErrReservationCandidateInvalid) {
				t.Fatalf("invalid route candidate admitted: %v", err)
			}
		})
	}
	a := testRouteReservationAdmission(t, 1, "8.8.8.8", "8.8.4.4", base)
	deadline := base.Add(55 * time.Second)
	got, err := validateCandidateAdmission(a, deadline.Add(-time.Nanosecond))
	if err != nil || !got.eligibleUntil.Equal(deadline) {
		t.Fatalf("original expiry changed: %v %v", got.eligibleUntil, err)
	}
	if _, err := validateCandidateAdmission(a, deadline); !errors.Is(err, ErrReservationCandidateExpired) {
		t.Fatalf("expired candidate admitted: %v", err)
	}
	if _, err := mintReserveEgressCandidate(newSeedSigner(), a, a.routeProbe.Entry.ObservedAt.Add(55*time.Second)); !errors.Is(err, ErrReservationCandidateExpired) {
		t.Fatalf("newer exit observation extended evidence: %v", err)
	}
}

func TestRouteReservationSharesDurableUniqueness(t *testing.T) {
	base := reservationTestBase
	for _, tt := range []struct {
		name          string
		firstRoute    bool
		firstExit     string
		wantCollision bool
	}{
		{name: "single and double share exit", firstExit: "8.8.4.4", wantCollision: true},
		{name: "two routes share exit", firstRoute: true, firstExit: "8.8.4.4", wantCollision: true},
		{name: "two routes share entry", firstRoute: true, firstExit: "4.2.2.1"},
		{name: "another exit can equal route entry", firstExit: "8.8.8.8"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, authority, _ := newTestAuthority(t)
			journal, err := authority.journal()
			if err != nil {
				t.Fatal(err)
			}
			first := testReservationAdmission(t, 1, 1, 1, tt.firstExit, base)
			if tt.firstRoute {
				first = testRouteReservationAdmission(t, 1, "8.8.8.8", tt.firstExit, base)
			}
			second := testRouteReservationAdmission(t, 2, "8.8.8.8", "8.8.4.4", base)
			commit := func(a candidateAdmission) (EgressReservation, error) {
				return reserveDurableEgressJournal(context.Background(), journal, a, func() time.Time {
					return a.reserveReceivedAt.Add(time.Second)
				})
			}
			hold, err := commit(first)
			if err != nil {
				t.Fatal(err)
			}
			other, err := commit(second)
			wantHolds := 2
			if tt.wantCollision {
				wantHolds = 1
				if !errors.Is(err, ErrReservationIPCollision) {
					t.Fatalf("same exit was admitted: %v", err)
				}
			} else if err != nil || other.IPv4 != second.routeProbe.Exit.IPv4 {
				t.Fatalf("disjoint exits were refused: %v", err)
			}
			items, err := authority.List()
			if err != nil || len(items) != wantHolds {
				t.Fatalf("wrong number of durable holds: %v %v", items, err)
			}
			if retained, err := authority.Lookup(hold.ID); err != nil || retained.IPv4 != hold.IPv4 {
				t.Fatalf("admission lost the earlier hold: %v", err)
			}
		})
	}
}

func TestRouteReservationAuthorityConcurrentProcesses(t *testing.T) {
	dir, authority, _ := newTestAuthority(t)
	winner := authorityRaceWinner(t, runAuthorityRace(t, dir,
		authorityRaceRequest{mode: "authority-reserve", number: 1},
		authorityRaceRequest{mode: "authority-reserve-route", number: 2}))
	items, err := authority.List()
	if err != nil || len(items) != 1 || items[0].Owner.RuntimeID != fmt.Sprintf("runtime_%032x", winner) ||
		items[0].IPv4.String() != "8.8.4.4" {
		t.Fatalf("incorrect durable ownership: %v %v", items, err)
	}
}

type routeReservationFlowTransport struct {
	reservationFlowTransport
}

func (f *routeReservationFlowTransport) RouteProbeTarget(_ context.Context, profileID, namespace string) (LabMultiProbeTarget, error) {
	f.calls = append(f.calls, "route target")
	target := f.fixture.target
	if target.ProfileID != profileID || target.Namespace != namespace {
		return LabMultiProbeTarget{}, errTestReservationTransport
	}
	if f.mode == "legacy target" {
		target.Policy = LabMultiProbeV2Op
	}
	return target, nil
}

func (f *routeReservationFlowTransport) ProbeEgressRoute(_ context.Context, profileID, namespace string,
	capability LabCapability,
) (LabRouteProbeInfo, error) {
	f.calls = append(f.calls, "route probe")
	a := f.fixture
	expected, err := NewLabRouteProbeIntent(profileID, namespace, a.target.IdentIPv4, a.target.TunnelGeneration)
	if err != nil || capability.Claims.Intent != expected || !verifyIssuedLabCapability(a.publicKey, capability) {
		return LabRouteProbeInfo{}, errTestReservationTransport
	}
	f.probeCapability, f.now = capability, a.probeReceivedAt
	info := *a.routeProbe
	info.AttemptNonce = capability.Claims.Nonce
	return info, nil
}

func (f *routeReservationFlowTransport) ReserveRouteEgressCandidate(_ context.Context, profileID, namespace string,
	capability LabCapability,
) (LabCandidateInfo, error) {
	f.calls = append(f.calls, "route candidate")
	a := f.fixture
	nonce := f.probeCapability.Claims.Nonce
	expected, err := NewLabReserveRouteEgressCandidateIntent(profileID, namespace, a.target.IdentIPv4, a.target.TunnelGeneration, nonce)
	if err != nil || capability.Claims.Intent != expected || capability.Claims.Nonce == nonce ||
		!verifyIssuedLabCapability(a.publicKey, capability) {
		return LabCandidateInfo{}, errTestReservationTransport
	}
	f.now = a.reserveReceivedAt
	receipt := a.receipt
	receipt.EvidenceNonce, receipt.ReservationNonce = nonce, capability.Claims.Nonce
	if f.mode == "entry receipt" {
		receipt.IPv4 = a.routeProbe.Entry.IPv4
	}
	return receipt, nil
}

func (f *routeReservationFlowTransport) PrepareEgressLease(context.Context, string, string, LabCapability) (LabPreparedLeaseInfo, error) {
	f.calls = append(f.calls, "prepare")
	return LabPreparedLeaseInfo{}, errTestReservationTransport
}

func TestRouteReservationFlow(t *testing.T) {
	base := reservationTestBase
	for _, tt := range []struct {
		mode      string
		wantCalls []string
		wantErr   error
	}{
		{mode: "success", wantCalls: []string{"route target", "route probe", "route candidate"}},
		{mode: "legacy target", wantCalls: []string{"route target"}, wantErr: ErrReservationCandidateInvalid},
		{mode: "entry receipt", wantCalls: []string{"route target", "route probe", "route candidate"}, wantErr: ErrReservationCandidateInvalid},
		{mode: "prepare", wantErr: ErrReservationCandidateInvalid},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			_, authority, signer := newTestAuthority(t)
			journal, err := authority.journal()
			if err != nil {
				t.Fatal(err)
			}
			a := testRouteReservationAdmission(t, 1, "8.8.8.8", "8.8.4.4", base)
			transport := &routeReservationFlowTransport{reservationFlowTransport{fixture: a, now: base, mode: tt.mode}}
			trust := withRuntimeState(t, ReservationContext{Profile: a.profile, Binding: a.binding, Runtime: a.runtime,
				Helper: a.helper, Lab: a.lab})
			var hold EgressReservation
			if tt.mode == "prepare" {
				_, err = authority.reserveAndPrepareEgressAt(context.Background(), transport, signer, trust, transport.clock)
			} else {
				hold, err = reserveVerifiedEgressJournalAt(context.Background(), journal, transport, signer, trust, transport.clock)
			}
			if !errors.Is(err, tt.wantErr) || !slices.Equal(transport.calls, tt.wantCalls) {
				t.Fatalf("unexpected workflow outcome: %v %v", transport.calls, err)
			}
			items, err := authority.List()
			if err != nil || tt.wantErr == nil && (len(items) != 1 || hold.IPv4 != a.routeProbe.Exit.IPv4) ||
				tt.wantErr != nil && len(items) != 0 {
				t.Fatalf("unexpected journal state: %v %v", items, err)
			}
		})
	}
}

func TestRouteReservationUnconfirmedRetirementKeepsHold(t *testing.T) {
	base := reservationTestBase
	_, authority, signer := newTestAuthority(t)
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	candidate := testRouteReservationAdmission(t, 1, "8.8.8.8", "8.8.4.4", base)
	hold, err := reserveDurableEgressJournal(context.Background(), journal, candidate, func() time.Time {
		return base.Add(11 * time.Second)
	})
	if err != nil {
		t.Fatal(err)
	}
	record, err := authority.Lookup(hold.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := base.Add(3 * time.Minute)
	release := releaseAdmissionFor(t, authority.Info(), signer, record, candidate, now)
	f := releaseTestFixture{authority: authority, journal: journal, signer: signer, admission: release, now: now}
	transport := &releaseFlowTransport{fixture: f, now: now, mode: "lost response"}
	if _, err := f.releaseWith(context.Background(), transport, signer, candidate.runtime); !errors.Is(err, ErrLeaseRevocationUnconfirmed) ||
		transport.capability.Claims.Intent.TunnelGeneration != hold.Owner.TunnelGeneration {
		t.Fatalf("uncertain route retirement or wrong generation: %v", err)
	}
	if retained, err := authority.Lookup(hold.ID); err != nil || retained.IPv4 != hold.IPv4 {
		t.Fatalf("uncertain retirement released the hold: %v", err)
	}
	transport.mode = ""
	if result, err := f.releaseWith(context.Background(), transport, signer, candidate.runtime); err != nil || !result.RevokedLease.GenerationRetired {
		t.Fatalf("confirmed route retirement did not release the hold: %v", err)
	}
}
