package control

import (
	"errors"
	"testing"
	"time"
)

func TestMultiLeaseSameRuntime(t *testing.T) {
	base := reservationTestBase
	r := testRegistryAt(base.Add(11 * time.Second))

	a, err := r.reserve(testReservationAdmission(t, 1, 1, 1, "8.8.4.4", base))
	if err != nil {
		t.Fatal(err)
	}

	b, err := r.reserve(testReservationAdmission(t, 2, 1, 2, "8.8.8.8", base))
	if err != nil {
		t.Fatal(err)
	}

	if a.Owner.RuntimeID != b.Owner.RuntimeID || a.Owner.HelperEpoch != b.Owner.HelperEpoch ||
		a.Owner.Namespace == b.Owner.Namespace || a.Owner.TunnelGeneration == b.Owner.TunnelGeneration {
		t.Fatal("invalid multi-lease ownership")
	}

	for _, test := range []struct {
		name      string
		admission candidateAdmission
		want      error
	}{
		{"duplicate IP", testReservationAdmission(t, 3, 1, 3, "8.8.4.4", base), ErrReservationIPCollision},
		{"duplicate generation", testReservationAdmission(t, 3, 1, 1, "9.9.9.9", base), ErrReservationOwnerHeld},
		{"duplicate namespace", testLeaseAdmission(t,
			testLeaseNumbers{profile: 3, runtime: 1, helper: 1, namespace: 1, generation: 3}, "9.9.9.9", base),
			ErrReservationOwnerHeld},
		{"duplicate namespace in a later helper epoch", testLeaseAdmission(t,
			testLeaseNumbers{profile: 3, runtime: 1, helper: 2, namespace: 1, generation: 3}, "9.9.9.9", base),
			ErrReservationOwnerHeld},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := r.reserve(test.admission); !errors.Is(err, test.want) {
				t.Fatalf("unexpected admission: %v", err)
			}
		})
	}

	assertReservationIndexes(t, r, 2)

	for _, test := range []struct {
		name    string
		numbers testLeaseNumbers
		ip      string
	}{
		{"generation of another helper epoch", testLeaseNumbers{profile: 3, runtime: 1, helper: 2, namespace: 3,
			generation: 1}, "9.9.9.9"},
		{"namespace of another runtime", testLeaseNumbers{profile: 4, runtime: 2, helper: 3, namespace: 1,
			generation: 1}, "1.1.1.1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := r.reserve(testLeaseAdmission(t, test.numbers, test.ip, base)); err != nil {
				t.Fatalf("an owner outside the conflict scope was refused: %v", err)
			}
		})
	}

	assertReservationIndexes(t, r, 4)
}
