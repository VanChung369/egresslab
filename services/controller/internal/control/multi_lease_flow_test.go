//go:build windows || linux || darwin

package control

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// newSameRuntimePreparation builds a preparation in runtime 1 and its one helper epoch, against a
// shared authority.
func newSameRuntimePreparation(t *testing.T, authority *ReservationAuthority, profile, generation int, ip string) (
	*preparationFlowTransport, ReservationContext, *seedSigner) {
	t.Helper()

	admission := testReservationAdmission(t, profile, 1, generation, ip, reservationTestBase)

	transport := &preparationFlowTransport{
		authority:                authority,
		reservationFlowTransport: &reservationFlowTransport{fixture: admission, now: reservationTestBase},
	}

	trust := withRuntimeState(t, ReservationContext{
		Profile: admission.profile,
		Binding: admission.binding,
		Runtime: admission.runtime,
		Helper:  admission.helper,
		Lab:     admission.lab,
	})

	return transport, trust, newSeedSigner()
}

func requireDurableHolds(t *testing.T, authority *ReservationAuthority, holds ...EgressReservation) {
	t.Helper()

	items, err := authority.List()
	if err != nil || len(items) != len(holds) {
		t.Fatalf("expected %d durable holds, got %d: %v", len(holds), len(items), err)
	}

	for _, hold := range holds {
		if current, err := authority.Lookup(hold.ID); err != nil || current != hold {
			t.Fatalf("hold %s changed: %v", hold.ID, err)
		}
	}
}

func requireReplayedHolds(t *testing.T, dir string, holds ...EgressReservation) {
	t.Helper()

	reopened, err := OpenReservationAuthority(dir, newSeedSigner())
	if err != nil {
		t.Fatal(err)
	}

	requireDurableHolds(t, reopened, holds...)
}

func TestMultiLeasePreparationAndRelease(t *testing.T) {
	dir, authority, _ := newTestAuthority(t)
	ctx := context.Background()

	a, trustA, signerA := newSameRuntimePreparation(t, authority, 1, 1, "8.8.4.4")
	b, trustB, signerB := newSameRuntimePreparation(t, authority, 2, 2, "8.8.8.8")

	first, err := authority.reserveAndPrepareEgressAt(ctx, a, signerA, trustA, a.clock)
	if err != nil {
		t.Fatal(err)
	}

	second, err := authority.reserveAndPrepareEgressAt(ctx, b, signerB, trustB, b.clock)
	if err != nil {
		t.Fatal(err)
	}

	ownerA, ownerB := first.Reservation.Owner, second.Reservation.Owner
	if ownerA.RuntimeID != ownerB.RuntimeID || ownerA.HelperEpoch != ownerB.HelperEpoch ||
		first.PreparedLease.IPv4 == second.PreparedLease.IPv4 ||
		!first.PreparedLease.matchesReservation(authority.Info(), first.Reservation) ||
		!second.PreparedLease.matchesReservation(authority.Info(), second.Reservation) {
		t.Fatal("two leases of one runtime were not prepared")
	}

	holdA, err := authority.Lookup(first.Reservation.ID)
	if err != nil {
		t.Fatal(err)
	}

	holdB, err := authority.Lookup(second.Reservation.ID)
	if err != nil {
		t.Fatal(err)
	}

	requireDurableHolds(t, authority, holdA, holdB)
	requireReplayedHolds(t, dir, holdA, holdB)

	mintedAt := reservationTestBase.Add(2 * time.Minute)
	transport := &releaseFlowTransport{
		fixture: releaseTestFixture{
			authority: authority,
			admission: releaseAdmissionFor(t, authority.Info(), signerA, holdA, a.fixture, mintedAt),
		},
		now:  mintedAt,
		mode: "lost response",
	}

	release := func() (ReleasedEgressResult, error) {
		return authority.releaseEgressAt(ctx, holdA.ID, transport, signerA, trustA.Runtime, transport.clock)
	}

	if _, err := release(); !errors.Is(err, ErrLeaseRevocationUnconfirmed) {
		t.Fatalf("unexpected release result: %v", err)
	}

	requireDurableHolds(t, authority, holdA, holdB)

	revokeB, err := revokeIntentFromHold(authority.Info(), holdB)
	if err != nil {
		t.Fatal(err)
	}

	transport.mode = ""

	for _, test := range []struct {
		name string
		edit func(*LabRevokedLeaseInfo)
	}{
		{"B's reservation", func(r *LabRevokedLeaseInfo) { r.Intent.ReservationID = holdB.ID }},
		{"B's generation", func(r *LabRevokedLeaseInfo) { r.Intent.TunnelGeneration = holdB.Owner.TunnelGeneration }},
		{"B's revocation", func(r *LabRevokedLeaseInfo) { r.Intent = revokeB }},
		{"generation not retired", func(r *LabRevokedLeaseInfo) { r.GenerationRetired = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport.receiptEdit = test.edit

			if _, err := release(); !errors.Is(err, ErrLeaseRevocationUnconfirmed) {
				t.Fatalf("a mismatched receipt was accepted: %v", err)
			}

			requireDurableHolds(t, authority, holdA, holdB)
		})
	}

	transport.receiptEdit = nil

	result, err := release()
	if err != nil || !result.RevokedLease.GenerationRetired || result.Reservation.ID != holdA.ID {
		t.Fatalf("A release failed: %v", err)
	}

	if _, err := authority.Lookup(holdA.ID); !errors.Is(err, ErrReservationNotFound) {
		t.Fatal("A remains reserved")
	}

	requireDurableHolds(t, authority, holdB)
	requireReplayedHolds(t, dir, holdB)

	// Profile 1 reconnects in the same runtime and namespace with a new generation and A's old address.
	again, trustAgain, signerAgain := newSameRuntimePreparation(t, authority, 1, 3, "8.8.4.4")

	third, err := authority.reserveAndPrepareEgressAt(ctx, again, signerAgain, trustAgain, again.clock)
	if err != nil {
		t.Fatalf("a retired namespace and address were not reusable: %v", err)
	}

	if third.Reservation.Owner.Namespace != holdA.Owner.Namespace || third.Reservation.IPv4 != holdA.IPv4 {
		t.Fatal("invalid reconnect fixture")
	}

	holdAgain, err := authority.Lookup(third.Reservation.ID)
	if err != nil {
		t.Fatal(err)
	}

	requireReplayedHolds(t, dir, holdB, holdAgain)
}

func TestMultiLeasePreparationFailureKeepsHolds(t *testing.T) {
	dir, authority, _ := newTestAuthority(t)
	ctx := context.Background()

	a, trustA, signerA := newSameRuntimePreparation(t, authority, 1, 1, "8.8.4.4")

	first, err := authority.reserveAndPrepareEgressAt(ctx, a, signerA, trustA, a.clock)
	if err != nil {
		t.Fatal(err)
	}

	holdA, err := authority.Lookup(first.Reservation.ID)
	if err != nil {
		t.Fatal(err)
	}

	contender, trustContender, signerContender := newSameRuntimePreparation(t, authority, 3, 3, "8.8.4.4")

	if _, err := authority.reserveAndPrepareEgressAt(ctx, contender, signerContender, trustContender,
		contender.clock); !errors.Is(err, ErrReservationIPCollision) {
		t.Fatalf("one address admitted twice in a runtime: %v", err)
	}

	if signerContender.signs != 2 || !slices.Equal(contender.calls, []string{"target", "probe", "candidate"}) {
		t.Fatal("the collision reached preparation")
	}

	b, trustB, signerB := newSameRuntimePreparation(t, authority, 2, 2, "8.8.8.8")
	b.prepareMode = "refused"

	result, err := authority.reserveAndPrepareEgressAt(ctx, b, signerB, trustB, b.clock)
	if !errors.Is(err, ErrLeasePreparationUnconfirmed) || result != (PreparedEgressResult{}) {
		t.Fatalf("invalid post-commit outcome: %+v %v", result, err)
	}

	if signerB.signs != 3 {
		t.Fatal("the preparation was retried")
	}

	items, err := authority.List()
	if err != nil || len(items) != 2 {
		t.Fatalf("a preparation failure changed the holds: %v", err)
	}

	var holdB EgressReservation

	for _, item := range items {
		if item.ID != holdA.ID {
			holdB = item
		}
	}

	if holdB.Owner.ProfileID != b.fixture.profile.ID || holdB.IPv4.String() != "8.8.8.8" {
		t.Fatal("the failed preparation lost its durable hold")
	}

	requireDurableHolds(t, authority, holdA, holdB)
	requireReplayedHolds(t, dir, holdA, holdB)
}

func TestMultiLeaseSameRuntimeRace(t *testing.T) {
	_, authority, _ := newTestAuthority(t)

	admissions := make([]candidateAdmission, 8)
	for i := range admissions {
		admissions[i] = testReservationAdmission(t, i+1, 1, i+1, "8.8.4.4", reservationTestBase)
	}

	contendDurableReservations(t, authority, admissions)

	if items, err := authority.List(); err != nil || items[0].Owner.RuntimeID != admissions[0].runtime.ID {
		t.Fatalf("incorrect durable ownership: %v", err)
	}
}

func TestMultiLeaseReserveProcesses(t *testing.T) {
	dir, authority, _ := newTestAuthority(t)

	winner := authorityRaceWinner(t, runAuthorityRace(t, dir,
		authorityRaceRequest{mode: "authority-reserve-same-runtime", number: 1},
		authorityRaceRequest{mode: "authority-reserve-same-runtime", number: 2}))

	items, err := authority.List()
	if err != nil || len(items) != 1 || items[0].Owner.ProfileID != fmt.Sprintf("profile_%016x", winner) ||
		items[0].Owner.RuntimeID != fmt.Sprintf("runtime_%032x", 1) || items[0].IPv4.String() != "8.8.4.4" {
		t.Fatalf("incorrect durable ownership: %v", err)
	}
}
