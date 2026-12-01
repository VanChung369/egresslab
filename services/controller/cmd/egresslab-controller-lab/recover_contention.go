package main

import (
	"context"
	"fmt"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// retryRecoveryContention runs again only on an explicit busy answer, for up to recoveryBusyWait from
// the first one; then the recovery stops and leaves what it holds. Only for operations whose busy
// answer never follows a completed mutation, so a retry never repeats one that succeeded.
func retryRecoveryContention[T any](ctx context.Context, retryJournal bool, run func() (T, error)) (T, error) {
	var (
		result   T
		deadline time.Time
	)

	for {
		if err := ctx.Err(); err != nil {
			return result, &recoveryStop{err}
		}

		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return result, &recoveryStop{fmt.Errorf("recovery contention deadline: %w", context.DeadlineExceeded)}
		}

		value, err := run()
		result = value

		if err == nil {
			return result, nil
		}

		if recoveryTerminal(err) {
			return result, err
		}

		code := labruntime.ErrorCode(err)
		if code != labruntime.CodeLabBusy && (!retryJournal || code != codeReservationBusy) {
			return result, err
		}

		if deadline.IsZero() {
			deadline = time.Now().Add(recoveryBusyWait)
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return result, &recoveryStop{fmt.Errorf("recovery remained busy: %w", err)}
		}

		timer := time.NewTimer(min(recoveryBusyGap, remaining))

		select {
		case <-ctx.Done():
			timer.Stop()
			return result, &recoveryStop{ctx.Err()}
		case <-timer.C:
		}
	}
}
