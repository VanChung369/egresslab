package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func shortContentionTimings(t *testing.T) {
	t.Helper()

	wait, gap := recoveryBusyWait, recoveryBusyGap
	recoveryBusyWait, recoveryBusyGap = 100*time.Millisecond, time.Millisecond

	t.Cleanup(func() { recoveryBusyWait, recoveryBusyGap = wait, gap })
}

func TestRecoveryContentionRetriesBusy(t *testing.T) {
	shortContentionTimings(t)

	for _, tt := range []struct {
		name         string
		code         string
		retryJournal bool
	}{
		{"lab busy", labruntime.CodeLabBusy, false},
		{"journal busy", codeReservationBusy, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0

			result, err := retryRecoveryContention(context.Background(), tt.retryJournal, func() (int, error) {
				if calls++; calls <= 3 {
					return 0, labruntime.Errorf(tt.code, "another profile is busy")
				}

				return 42, nil
			})

			if err != nil || result != 42 || calls != 4 {
				t.Fatalf("incorrect contention result: %d, %d, %v", result, calls, err)
			}
		})
	}
}

func TestRecoveryContentionStopsOnUncertainty(t *testing.T) {
	shortContentionTimings(t)

	for _, tt := range []struct {
		code         string
		retryJournal bool
	}{
		{labruntime.CodeStateUncertain, true},
		{labruntime.CodeRuntimeUnavailable, true},
		{labruntime.CodeAuthorizationDenied, true},
		{labruntime.CodeOwnershipMismatch, true},
		{labruntime.CodeLabNotFound, true},
		{codeLeasePreparationUnconfirmed, true},
		{codeReservationBusy, false},
	} {
		t.Run(tt.code, func(t *testing.T) {
			calls := 0

			_, err := retryRecoveryContention(context.Background(), tt.retryJournal, func() (int, error) {
				calls++
				return 0, labruntime.Errorf(tt.code, "synthetic failure")
			})

			if labruntime.ErrorCode(err) != tt.code || calls != 1 {
				t.Fatalf("unsafe retry: %d calls, %v", calls, err)
			}
		})
	}

	t.Run("stop with a busy cause", func(t *testing.T) {
		calls := 0

		_, err := retryRecoveryContention(context.Background(), true, func() (int, error) {
			calls++
			return 0, &recoveryStop{Err: labruntime.Errorf(labruntime.CodeLabBusy, "busy, but final")}
		})

		var stop *recoveryStop
		if !errors.As(err, &stop) || calls != 1 {
			t.Fatalf("a stop was retried: %d calls, %v", calls, err)
		}
	})
}

// Both ways out at the deadline report the busy answer, never a context error: a gap longer than
// what is left sleeps to the deadline and leaves at the next check.
func TestRecoveryContentionDeadline(t *testing.T) {
	for _, gap := range []time.Duration{time.Millisecond, time.Hour} {
		t.Run(gap.String(), func(t *testing.T) {
			shortContentionTimings(t)
			recoveryBusyGap = gap

			calls := 0
			started := time.Now()

			_, err := retryRecoveryContention(context.Background(), false, func() (int, error) {
				calls++
				return 0, labruntime.Errorf(labruntime.CodeLabBusy, "busy")
			})

			var stop *recoveryStop
			if !errors.As(err, &stop) || labruntime.ErrorCode(err) != labruntime.CodeLabBusy ||
				errors.Is(err, context.DeadlineExceeded) || time.Since(started) < recoveryBusyWait {
				t.Fatalf("contention did not stop at its deadline as busy: %d calls, %v", calls, err)
			}
		})
	}
}

func TestRecoveryContentionCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	calls := 0

	_, err := retryRecoveryContention(ctx, false, func() (int, error) {
		calls++
		return 0, nil
	})

	var stop *recoveryStop
	if !errors.Is(err, context.Canceled) || !errors.As(err, &stop) || calls != 0 {
		t.Fatal("cancelled recovery ran an operation")
	}
}

func TestRecoveryContentionCancelledWhileBusy(t *testing.T) {
	shortContentionTimings(t)
	recoveryBusyWait, recoveryBusyGap = time.Hour, time.Hour

	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	done := make(chan error, 1)

	go func() {
		_, err := retryRecoveryContention(ctx, false, func() (int, error) {
			calls++
			cancel()

			return 0, labruntime.Errorf(labruntime.CodeLabBusy, "busy")
		})
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || calls != 1 {
			t.Fatalf("a cancelled wait ran again: %d calls, %v", calls, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a cancelled wait did not return")
	}
}
