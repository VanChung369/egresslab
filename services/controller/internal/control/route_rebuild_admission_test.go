//go:build windows || linux || darwin

package control

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"
)

type rebuildAdmissionFixture struct {
	authority *ReservationAuthority
	signer    *seedSigner
	journal   reservationJournalSpec
	initial   candidateAdmission
	previous  EgressReservation
}

func newRebuildAdmissionFixture(t *testing.T) rebuildAdmissionFixture {
	t.Helper()
	_, authority, signer := newTestAuthority(t)
	journal, err := authority.journal()
	if err != nil {
		t.Fatal(err)
	}
	initial := testRouteReservationAdmission(t, 1, "8.8.8.8", "8.8.4.4", reservationTestBase)
	hold, err := reserveDurableEgressJournal(t.Context(), journal, initial, func() time.Time {
		return reservationTestBase.Add(11 * time.Second)
	})
	if err != nil {
		t.Fatal(err)
	}
	previous, err := authority.Lookup(hold.ID)
	if err != nil {
		t.Fatal(err)
	}
	return rebuildAdmissionFixture{authority: authority, signer: signer, journal: journal, initial: initial, previous: previous}
}

func (f rebuildAdmissionFixture) release(t *testing.T, mode string) error {
	t.Helper()
	now := reservationTestBase.Add(3 * time.Minute)
	admission := releaseAdmissionFor(t, f.authority.Info(), f.signer, f.previous, f.initial, now)
	fixture := releaseTestFixture{authority: f.authority, journal: f.journal, signer: f.signer, admission: admission, now: now}
	transport := &releaseFlowTransport{fixture: fixture, now: now, mode: mode}
	_, err := fixture.releaseWith(t.Context(), transport, f.signer, f.initial.runtime)
	return err
}

func TestRouteRebuildRequiresRetirement(t *testing.T) {
	f := newRebuildAdmissionFixture(t)
	c := &routeRebuildConstraint{previous: f.previous, sameIP: true}
	check := func(c *routeRebuildConstraint, want error) {
		t.Helper()
		s, err := loadReservationJournalState(f.journal)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.checkRouteRebuildHistory(c); !errors.Is(err, want) {
			t.Fatalf("retirement gate: got %v, want %v", err, want)
		}
	}
	check(c, ErrRouteRebuildRetirementUnconfirmed)
	if err := f.release(t, "lost response"); !errors.Is(err, ErrLeaseRevocationUnconfirmed) {
		t.Fatal(err)
	}
	check(c, ErrRouteRebuildRetirementUnconfirmed)
	if err := f.release(t, ""); err != nil {
		t.Fatal(err)
	}
	check(c, nil)

	// The historical ID and owner must attest the exact record, including the Exit IP.
	altered := *c
	altered.previous.IPv4 = netip.MustParseAddr("4.2.2.1")
	check(&altered, ErrRouteRebuildIdentity)
	altered = *c
	altered.previous.ID = "reservation_ffffffffffffffffffffffffffffffff"
	check(&altered, ErrRouteRebuildRetirementUnconfirmed)
}

func TestRouteRebuildPreparation(t *testing.T) {
	steps := []string{"route target", "route probe", "route candidate", "prepare"}
	for _, tc := range []struct {
		name, exit, mode string
		want             error
		calls            int
		newHold          bool
	}{
		{"active previous hold", "8.8.4.4", "", ErrRouteRebuildRetirementUnconfirmed, 0, false},
		{"unconfirmed retirement", "8.8.4.4", "", ErrRouteRebuildRetirementUnconfirmed, 0, false},
		{"wrong previous digest", "8.8.4.4", "", ErrRouteRebuildIdentity, 0, false},
		{"interface 5", "8.8.4.4", "", ErrReservationCandidateInvalid, 0, false},
		{"changed exit", "9.9.8.8", "", ErrRouteRebuildExitChanged, 2, false},
		{"change approved", "9.9.8.8", "", nil, 4, true},
		{"same exit", "8.8.4.4", "", nil, 4, true},
		{"preparation refused", "8.8.4.4", "refused", ErrLeasePreparationUnconfirmed, 4, true},
		{"wrong receipt topology", "8.8.4.4", "wrong topology", ErrLeasePreparationUnconfirmed, 4, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRebuildAdmissionFixture(t)
			switch tc.name {
			case "active previous hold":
			case "unconfirmed retirement":
				if err := f.release(t, "lost response"); !errors.Is(err, ErrLeaseRevocationUnconfirmed) {
					t.Fatal(err)
				}
			default:
				if err := f.release(t, ""); err != nil {
					t.Fatal(err)
				}
			}
			previous := f.previous
			if tc.name == "wrong previous digest" {
				previous.IPv4 = netip.MustParseAddr("4.2.2.1")
			}
			base := reservationTestBase.Add(4 * time.Minute)
			numbers := testLeaseNumbers{profile: 1, runtime: 1, helper: 1, namespace: 2, generation: 2}
			a := testRouteReservationAdmissionForNumbers(t, numbers, "4.2.2.1", tc.exit, base)
			a.helper.Interface = LabRouteTrafficInterface
			if tc.name == "interface 5" {
				a.helper.Interface = LabRouteMonitorInterface
			}
			transport := &routePreparationFlowTransport{authority: f.authority, prepareMode: tc.mode,
				routeReservationFlowTransport: routeReservationFlowTransport{reservationFlowTransport{fixture: a, now: base}}}
			trust := withRuntimeState(t, ReservationContext{Profile: a.profile, Binding: a.binding, Runtime: a.runtime,
				Helper: a.helper, Lab: a.lab})
			result, err := f.authority.reserveAndPrepareRebuiltRouteAt(t.Context(), transport, f.signer, trust, previous,
				tc.name != "change approved", transport.clock)
			if !errors.Is(err, tc.want) || !slices.Equal(transport.calls, steps[:tc.calls]) {
				t.Fatalf("result %v, calls %v, want %v and %v", err, transport.calls, tc.want, steps[:tc.calls])
			}
			holds, err := f.authority.List()
			if err != nil {
				t.Fatal(err)
			}
			if tc.newHold {
				if result.Reservation.ID == previous.ID || len(holds) != 1 || holds[0].ID != result.Reservation.ID ||
					holds[0].IPv4.String() != tc.exit || holds[0].Owner.TunnelGeneration == previous.Owner.TunnelGeneration {
					t.Fatalf("replacement was not committed exactly once: %+v", holds)
				}
				if tc.want == nil && (!result.PreparedLease.matchesReservation(f.authority.Info(), result.Reservation) ||
					result.PreparedLease.Topology != TopologyDoubleHop) {
					t.Fatal("prepared receipt did not describe the new hold")
				}
			} else if result.Reservation.ID != "" || len(holds) > 1 || (len(holds) == 1 && holds[0].ID != previous.ID) {
				t.Fatalf("refusal produced a new hold: %+v", holds)
			}
			if (tc.name == "active previous hold" || tc.name == "unconfirmed retirement") &&
				(len(holds) != 1 || holds[0] != previous) {
				t.Fatal("previous hold changed without a confirmed retirement")
			}
			if tc.want != nil && result.PreparedLease != (LabPreparedLeaseInfo{}) {
				t.Fatal("failure returned a prepared receipt")
			}
		})
	}
}

func TestRouteRebuildConstraint(t *testing.T) {
	f := newRebuildAdmissionFixture(t)
	c := &routeRebuildConstraint{previous: f.previous, sameIP: true}
	target := f.initial.target
	target.Namespace = "egresslab-lab-ffffffffffffffff"
	target.TunnelGeneration = testLabGenerationB
	if err := c.checkTarget(target); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*LabMultiProbeTarget){
		"old namespace":   func(x *LabMultiProbeTarget) { x.Namespace = f.previous.Owner.Namespace },
		"old generation":  func(x *LabMultiProbeTarget) { x.TunnelGeneration = f.previous.Owner.TunnelGeneration },
		"foreign runtime": func(x *LabMultiProbeTarget) { x.RuntimeID = "runtime_ffffffffffffffffffffffffffffffff" },
		"foreign helper":  func(x *LabMultiProbeTarget) { x.HelperID = "helper_ffffffffffffffffffffffffffffffff" },
		"changed policy":  func(x *LabMultiProbeTarget) { x.Policy = LabMultiProbeV2Op },
		"changed pin":     func(x *LabMultiProbeTarget) { x.IdentIPv4 = "9.9.9.10" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := target
			mutate(&bad)
			if err := c.checkTarget(bad); !errors.Is(err, ErrRouteRebuildIdentity) {
				t.Fatalf("invalid route identity accepted: %v", err)
			}
		})
	}
	if err := c.checkExit(netip.MustParseAddr("4.2.2.1")); !errors.Is(err, ErrRouteRebuildExitChanged) {
		t.Fatalf("changed Exit accepted: %v", err)
	}
}

type rebuildFlowTransport struct {
	*routeReservationFlowTransport
	beforeCandidate func()
}

func (f rebuildFlowTransport) ReserveRouteEgressCandidate(ctx context.Context, profileID, namespace string,
	capability LabCapability,
) (LabCandidateInfo, error) {
	if f.beforeCandidate != nil {
		f.beforeCandidate()
	}
	return f.routeReservationFlowTransport.ReserveRouteEgressCandidate(ctx, profileID, namespace, capability)
}

func TestRouteRebuildReservationWorkflow(t *testing.T) {
	for _, tt := range []struct {
		name   string
		sameIP bool
		exit   string
		want   error
		calls  int
	}{
		{name: "same exit with changed entry", sameIP: true, exit: "8.8.4.4", calls: 3},
		{name: "changed exit", sameIP: true, exit: "9.9.8.8", want: ErrRouteRebuildExitChanged, calls: 2},
		{name: "changed exit approved", exit: "9.9.8.8", calls: 3},
		{name: "old generation", sameIP: true, exit: "8.8.4.4", want: ErrRouteRebuildIdentity, calls: 1},
		{name: "hold still active", sameIP: true, exit: "8.8.4.4", want: ErrRouteRebuildRetirementUnconfirmed},
		{name: "single hop takes exit", sameIP: true, exit: "8.8.4.4", want: ErrReservationIPCollision, calls: 3},
		{name: "canceled after commit", sameIP: true, exit: "8.8.4.4", want: ErrReservationStateUncertain, calls: 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRebuildAdmissionFixture(t)
			if tt.name != "hold still active" {
				if err := f.release(t, ""); err != nil {
					t.Fatal(err)
				}
			}
			base := reservationTestBase.Add(4 * time.Minute)
			numbers := testLeaseNumbers{profile: 1, runtime: 1, helper: 1, namespace: 2, generation: 2}
			if tt.name == "old generation" {
				numbers.generation = 1
			}
			a := testRouteReservationAdmissionForNumbers(t, numbers, "4.2.2.1", tt.exit, base)
			transport := rebuildFlowTransport{routeReservationFlowTransport: &routeReservationFlowTransport{
				reservationFlowTransport{fixture: a, now: base},
			}}
			if tt.name == "single hop takes exit" {
				transport.beforeCandidate = func() {
					other := testReservationAdmission(t, 2, 2, 2, tt.exit, base)
					if _, err := reserveDurableEgressJournal(t.Context(), f.journal, other, func() time.Time {
						return base.Add(11 * time.Second)
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
			trust := withRuntimeState(t, ReservationContext{Profile: a.profile, Binding: a.binding, Runtime: a.runtime,
				Helper: a.helper, Lab: a.lab})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			clock := func() time.Time {
				calls++
				if tt.name == "canceled after commit" && calls == 11 {
					cancel()
				}
				return transport.clock()
			}
			constraint := &routeRebuildConstraint{previous: f.previous, sameIP: tt.sameIP}
			before := f.signer.signs
			hold, err := reserveVerifiedEgressWithConstraintAt(ctx, f.journal, transport, f.signer, trust, constraint, clock)
			operations := []string{"route target", "route probe", "route candidate"}
			if !errors.Is(err, tt.want) || !slices.Equal(transport.calls, operations[:tt.calls]) {
				t.Fatalf("rebuild outcome and steps: %v %v", err, transport.calls)
			}
			if tt.name == "changed exit" && f.signer.signs != before+1 {
				t.Fatal("SameIP refusal minted a candidate")
			}
			items, err := f.authority.List()
			if err != nil {
				t.Fatal(err)
			}
			switch tt.name {
			case "same exit with changed entry", "changed exit approved", "canceled after commit":
				if len(items) != 1 || items[0].ID != hold.ID || items[0].IPv4 != a.routeProbe.Exit.IPv4 ||
					items[0].Owner.Namespace == f.previous.Owner.Namespace ||
					items[0].Owner.TunnelGeneration == f.previous.Owner.TunnelGeneration {
					t.Fatalf("incorrect rebuilt hold: %+v", items)
				}
			case "hold still active":
				if len(items) != 1 || items[0].ID != f.previous.ID {
					t.Fatal("unretired hold was lost")
				}
			case "single hop takes exit":
				if len(items) != 1 || items[0].Owner.RuntimeID != "runtime_00000000000000000000000000000002" {
					t.Fatalf("the collision replaced the other runtime's hold: %+v", items)
				}
			default:
				if len(items) != 0 {
					t.Fatalf("refused rebuild created a hold: %+v", items)
				}
			}
		})
	}
}

func TestRouteRebuildRevalidatesSameIPUnderJournalLock(t *testing.T) {
	f := newRebuildAdmissionFixture(t)
	if err := f.release(t, ""); err != nil {
		t.Fatal(err)
	}
	base := reservationTestBase.Add(4 * time.Minute)
	numbers := testLeaseNumbers{profile: 1, runtime: 1, helper: 1, namespace: 2, generation: 2}
	a := testRouteReservationAdmissionForNumbers(t, numbers, "4.2.2.1", "9.9.8.8", base)
	a.rebuild = &routeRebuildConstraint{previous: f.previous, sameIP: true}
	if _, err := reserveDurableEgressJournal(t.Context(), f.journal, a, func() time.Time {
		return base.Add(11 * time.Second)
	}); !errors.Is(err, ErrRouteRebuildExitChanged) {
		t.Fatalf("journal accepted a different Exit IP: %v", err)
	}
	if items, err := f.authority.List(); err != nil || len(items) != 0 {
		t.Fatalf("rejected SameIP admission left a hold: %+v %v", items, err)
	}
}
