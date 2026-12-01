package helperipc

import (
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
)

const retirementStorePreparation = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func retirementStoreCandidate(t *testing.T) CandidateInfo {
	t.Helper()

	f, _, req := newVerifiedCandidateFixture(t)

	candidate, err := runCandidateRequest(f, req)
	if err != nil {
		t.Fatal(err)
	}

	return candidate
}

func TestRetirementStoreSnapshotIsolation(t *testing.T) {
	var l LabLifecycle

	candidate := retirementStoreCandidate(t)

	if err := l.registerCandidateRetirement(candidate); err != nil {
		t.Fatal(err)
	}

	snapshot := l.candidateRetirementSnapshot(candidate.ReservationNonce)
	if snapshot == nil {
		t.Fatal("missing record")
	}

	snapshot.retired = true
	snapshot.authorityID = testLeaseAuthority

	if current := l.candidateRetirementSnapshot(candidate.ReservationNonce); current.retired || current.authorityID != "" {
		t.Fatal("a snapshot changed the stored record")
	}

	if l.candidateRetirementSnapshot(retirementStorePreparation) != nil {
		t.Fatal("a missing record has a snapshot")
	}
}

func TestRetirementStoreConcurrentNonce(t *testing.T) {
	var l LabLifecycle
	var accepted atomic.Int32
	var wg sync.WaitGroup

	candidate := retirementStoreCandidate(t)

	for range 32 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			err := l.registerCandidateRetirement(candidate)
			if err == nil {
				accepted.Add(1)
				return
			}

			if !errors.Is(err, errLabAuthorization) {
				t.Errorf("unexpected refusal: %v", err)
			}
		}()
	}

	wg.Wait()

	if accepted.Load() != 1 || len(l.candidateRetirements) != 1 {
		t.Fatal("a nonce was accepted twice")
	}
}

func TestRetirementStoreConcurrentCapacity(t *testing.T) {
	var l LabLifecycle
	var accepted atomic.Int32
	var wg sync.WaitGroup

	base := retirementStoreCandidate(t)

	for i := 0; i < maxCandidateRetirements-1; i++ {
		candidate := base
		candidate.ReservationNonce = fmt.Sprintf("%032x", i+1)

		if err := l.registerCandidateRetirement(candidate); err != nil {
			t.Fatal(err)
		}
	}

	for i := range 32 {
		wg.Add(1)

		go func(index int) {
			defer wg.Done()

			candidate := base
			candidate.ReservationNonce = fmt.Sprintf("%032x", maxCandidateRetirements+index)

			err := l.registerCandidateRetirement(candidate)
			if err == nil {
				accepted.Add(1)
				return
			}

			if !errors.Is(err, errLabLimit) {
				t.Errorf("unexpected refusal: %v", err)
			}
		}(i)
	}

	wg.Wait()

	if accepted.Load() != 1 || len(l.candidateRetirements) != maxCandidateRetirements {
		t.Fatal("the retirement capacity was exceeded")
	}
}

func TestRetirementStoreRefusesStaleBinding(t *testing.T) {
	var l LabLifecycle

	candidate := retirementStoreCandidate(t)

	if err := l.registerCandidateRetirement(candidate); err != nil {
		t.Fatal(err)
	}

	before := l.candidateRetirementSnapshot(candidate.ReservationNonce)

	if err := l.bindCandidateRetirement(before, testLeaseAuthority, testLeaseReservation, ""); err != nil {
		t.Fatal(err)
	}

	if err := l.bindCandidateRetirement(before, testLeaseAuthority, isolationReservationB, ""); !errors.Is(err, errLabUncertain) {
		t.Fatalf("a stale binding was accepted: %v", err)
	}

	if err := l.bindCandidateRetirement(l.candidateRetirementSnapshot(candidate.ReservationNonce), testLeaseAuthority,
		isolationReservationB, ""); !errors.Is(err, errLabUncertain) {
		t.Fatalf("a binding moved to another reservation: %v", err)
	}

	if current := l.candidateRetirementSnapshot(candidate.ReservationNonce); current.reservationID != testLeaseReservation {
		t.Fatal("the reservation binding was overwritten")
	}

	if l.candidateRetirementConfirmed(candidate, testLeaseAuthority, testLeaseReservation) {
		t.Fatal("retirement confirmed before the cleanup")
	}

	lab := LabInfo{ProfileID: candidate.ProfileID, Namespace: candidate.Namespace}

	l.mu.Lock()
	l.markCandidateGenerationRetiredLocked(lab, candidate.TunnelGeneration)
	l.mu.Unlock()

	if !l.candidateRetirementConfirmed(candidate, testLeaseAuthority, testLeaseReservation) {
		t.Fatal("the confirmed retirement is missing")
	}

	if l.candidateRetirementConfirmed(candidate, testLeaseAuthority, isolationReservationB) {
		t.Fatal("the retirement proved another reservation")
	}

	other := candidate
	other.IPv4 = netip.MustParseAddr("8.8.8.8")

	if l.candidateRetirementConfirmed(other, testLeaseAuthority, testLeaseReservation) {
		t.Fatal("the retirement proved another candidate")
	}

	retired := l.candidateRetirementSnapshot(candidate.ReservationNonce)

	if err := l.bindCandidateRetirement(retired, testLeaseAuthority, testLeaseReservation,
		retirementStorePreparation); !errors.Is(err, errLabUncertain) {
		t.Fatalf("a retired candidate was prepared: %v", err)
	}
}

func TestRetirementStoreRefusesPreparationAfterARevocationBound(t *testing.T) {
	var l LabLifecycle

	candidate := retirementStoreCandidate(t)

	if err := l.registerCandidateRetirement(candidate); err != nil {
		t.Fatal(err)
	}

	checked := l.candidateRetirementSnapshot(candidate.ReservationNonce)
	revocation := l.candidateRetirementSnapshot(candidate.ReservationNonce)

	if err := l.bindCandidateRetirement(revocation, testLeaseAuthority, testLeaseReservation, ""); err != nil {
		t.Fatal(err)
	}

	if err := l.bindCandidateRetirement(checked, testLeaseAuthority, testLeaseReservation,
		retirementStorePreparation); !errors.Is(err, errLabUncertain) {
		t.Fatalf("a preparation went ahead on a changed record: %v", err)
	}

	if current := l.candidateRetirementSnapshot(candidate.ReservationNonce); current.preparationNonce != "" {
		t.Fatal("the refused preparation was recorded")
	}

	current := l.candidateRetirementSnapshot(candidate.ReservationNonce)

	if err := l.bindCandidateRetirement(current, testLeaseAuthority, testLeaseReservation,
		retirementStorePreparation); err != nil {
		t.Fatalf("a preparation on the current record: %v", err)
	}

	if err := l.bindCandidateRetirement(l.candidateRetirementSnapshot(candidate.ReservationNonce), testLeaseAuthority,
		testLeaseReservation, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"); !errors.Is(err, errLabUncertain) {
		t.Fatalf("a candidate was prepared twice: %v", err)
	}
}

// twoRetirementCandidates registers two profiles' candidates for the same egress IPv4.
func twoRetirementCandidates(t *testing.T, l *LabLifecycle) (CandidateInfo, CandidateInfo) {
	t.Helper()

	a := retirementStoreCandidate(t)
	b := a

	b.ProfileID = tunnelTestProfile
	b.Namespace = snapshotLabB.Namespace
	b.TunnelGeneration = ipcGenerationB
	b.ReservationNonce = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	for _, candidate := range []CandidateInfo{a, b} {
		if err := l.registerCandidateRetirement(candidate); err != nil {
			t.Fatal(err)
		}
	}

	return a, b
}

func prepareRetirement(l *LabLifecycle, candidate CandidateInfo, reservationID, nonce string) error {
	return l.bindCandidateRetirement(l.candidateRetirementSnapshot(candidate.ReservationNonce), testLeaseAuthority,
		reservationID, nonce)
}

func TestConcurrentPreparationIPCollision(t *testing.T) {
	var l LabLifecycle

	a, b := twoRetirementCandidates(t, &l)

	start := make(chan struct{})
	results := make(chan error, 2)
	reservations := []string{testLeaseReservation, isolationReservationB}

	for i, candidate := range []CandidateInfo{a, b} {
		before := l.candidateRetirementSnapshot(candidate.ReservationNonce)

		go func() {
			<-start
			results <- l.bindCandidateRetirement(before, testLeaseAuthority, reservations[i], fmt.Sprintf("%032x", i+100))
		}()
	}

	close(start)

	accepted := 0

	for range 2 {
		switch err := <-results; {
		case err == nil:
			accepted++
		case errors.Is(err, errLabAuthorization):
		default:
			t.Fatalf("unexpected refusal: %v", err)
		}
	}

	if accepted != 1 {
		t.Fatalf("accepted %d preparations", accepted)
	}
}

func TestPreparationCollisions(t *testing.T) {
	t.Run("one reservation, two addresses", func(t *testing.T) {
		var l LabLifecycle

		a, b := twoRetirementCandidates(t, &l)
		b.IPv4 = netip.MustParseAddr("8.8.8.8")

		l.retirementMu.Lock()
		l.candidateRetirements[b.ReservationNonce].candidate = b
		l.retirementMu.Unlock()

		if err := prepareRetirement(&l, a, testLeaseReservation, retirementStorePreparation); err != nil {
			t.Fatal(err)
		}

		if err := prepareRetirement(&l, b, testLeaseReservation, "cccccccccccccccccccccccccccccccc"); !errors.Is(err,
			errLabAuthorization) {
			t.Fatalf("a reservation prepared twice: %v", err)
		}

		if err := prepareRetirement(&l, b, isolationReservationB, "cccccccccccccccccccccccccccccccc"); err != nil {
			t.Fatalf("another reservation and address: %v", err)
		}
	})

	t.Run("held until a confirmed retirement", func(t *testing.T) {
		var l LabLifecycle

		a, b := twoRetirementCandidates(t, &l)

		// Bound on acceptance: a preparation that then fails keeps its address, and so does a cleanup
		// not confirmed.
		if err := prepareRetirement(&l, a, testLeaseReservation, retirementStorePreparation); err != nil {
			t.Fatal(err)
		}

		if err := prepareRetirement(&l, b, isolationReservationB, "cccccccccccccccccccccccccccccccc"); !errors.Is(err,
			errLabAuthorization) {
			t.Fatalf("an address prepared twice: %v", err)
		}

		// The refused candidate can still be released.
		if err := prepareRetirement(&l, b, isolationReservationB, ""); err != nil {
			t.Fatalf("a refused candidate cannot be revoked: %v", err)
		}

		l.markCandidateGenerationRetiredLocked(LabInfo{ProfileID: a.ProfileID, Namespace: a.Namespace}, a.TunnelGeneration)

		if err := prepareRetirement(&l, b, isolationReservationB, "cccccccccccccccccccccccccccccccc"); err != nil {
			t.Fatalf("an address still held after a confirmed retirement: %v", err)
		}
	})
}
