package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
)

// recoveryPolicy is what the operator approved with -approve -recover for one serve-endpoint process.
type recoveryPolicy struct {
	enabled  bool
	sameIP   bool
	attempts int
	window   time.Duration // 0: attempts count for the whole process; else only those within it
}

func (p recoveryPolicy) labops() labops.RecoveryPolicy {
	return labops.RecoveryPolicy{Enabled: p.enabled, SameIP: p.sameIP, MaxAttempts: p.attempts, Window: p.window}
}

const (
	recoveryMaxAttempts = labops.RecoveryMaxAttempts
	recoveryMinWindow   = labops.RecoveryMinWindow
	recoveryMaxWindow   = labops.RecoveryMaxWindow
)

type recoveryStop = labops.RecoveryStop

// Spacing of the supervisor; variables so that tests can shorten them.
var (
	recoveryPoll            = 5 * time.Second
	recoveryBackoff         = 30 * time.Second
	recoveryMaxBackoff      = 5 * time.Minute
	recoveryProbes          = 4
	recoveryProbeGap        = 5 * time.Second
	recoveryUnreadable      = 3
	recoveryReleases        = 6
	recoveryReleaseGap      = time.Second
	recoveryOpTimeout       = labops.OpBound
	recoveryBusyWait        = labops.DefaultLeaseBusyWait
	recoveryBusyGap         = 250 * time.Millisecond
	recoveryReadBusyLimit   = 150 * time.Second
	errRecoverySnapshotBusy = labops.ErrRecoverySnapshotBusy
	errRecoveryExceeded     = labops.ErrRecoveryExceeded
	releaseAgain            = labops.ReleaseAgain

	// releaseHold is releaseEgress; tests stand in for a busy journal.
	releaseHold = (*session).releaseEgress
)

func recoveryTimings() labops.RecoveryTimings {
	return labops.RecoveryTimings{
		Poll: recoveryPoll, Unreadable: recoveryUnreadable, ReadBusyLimit: recoveryReadBusyLimit,
		Backoff: recoveryBackoff, MaxBackoff: recoveryMaxBackoff,
		Probes: recoveryProbes, ProbeGap: recoveryProbeGap,
		Releases: recoveryReleases, ReleaseGap: recoveryReleaseGap,
		OpTimeout: recoveryOpTimeout,
		BusyWait:  recoveryBusyWait, BusyGap: recoveryBusyGap,
		BindingWait: longBindingWait,
	}
}

func retryRecoveryContention[T any](ctx context.Context, retryJournal bool, run func() (T, error)) (T, error) {
	return labops.RetryRecoveryContention(ctx, recoveryTimings(), retryJournal, run)
}

func logRecovery(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "serve-endpoint: recovery: "+format+"\n", args...)
}

func windowNote(window time.Duration) string {
	if window == 0 {
		return ""
	}

	return " in the last " + window.String()
}

// superviseEndpoint watches the served route and replaces it after a fault. It returns only when the
// endpoint must stop: ctx ended (nil), or anything it may not recover from automatically.
func (s *session) superviseEndpoint(ctx context.Context, endpointID string, authority *control.ReservationAuthority,
	current *atomic.Pointer[endpointLive], policy recoveryPolicy) error {
	budget := labops.NewRecoveryBudget(policy.labops())

	for {
		live := current.Load()

		if err := s.ops().WatchRoute(ctx, recoveryTimings(), live.Plan); !errors.Is(err, labops.ErrRouteFaulted) {
			return err
		}

		// Nothing new is admitted until the route is replaced; the helper already closed the streams.
		current.Store(nil)
		if clients := live.Route.Clients; clients != nil {
			clients.End()
			wait, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := clients.WaitIdle(wait)
			cancel()
			if err != nil {
				return fmt.Errorf("the faulted hold was kept because its clients did not drain: %w", err)
			}
		}

		// With no attempt left, nothing is released or deleted: the operator decides.
		if budget.Exhausted(time.Now()) {
			logRecovery("lab faulted; no attempt left, the faulted hold and lab are left as they are")
			return errRecoveryExceeded
		}

		logRecovery("lab faulted; new connections are refused until the route is replaced")

		next, err := s.recoverEndpoint(ctx, endpointID, authority, live, policy, budget)
		if err != nil {
			logRecovery("stopped: %v", err)
			return err
		}

		current.Store(next)
		logRecovery("route replaced: reservation %s, same address %t, attempts used %d of %d%s",
			next.Plan.ReservationID, next.Hold.IPv4 == live.Hold.IPv4, budget.Used(time.Now()), policy.attempts,
			windowNote(policy.window))
	}
}

func (s *session) recoverEndpoint(ctx context.Context, endpointID string, authority *control.ReservationAuthority,
	faulted *endpointLive, policy recoveryPolicy, budget *labops.RecoveryBudget) (*endpointLive, error) {
	var next *endpointLive

	recovery := &labops.Recovery{
		Session:   s.ops(),
		Timings:   recoveryTimings(),
		Authority: authority,
		Policy:    policy.labops(),
		Budget:    budget,
		Log:       logRecovery,
		Release: func(op *labops.Session, reservationID string) (reservationReleaseCommandResult, error) {
			releasing := *s
			releasing.ctx, releasing.expectHelper = op.Ctx, op.ExpectHelper

			return releaseHold(&releasing, reservationID, false)
		},
		Preflight: func() error { return labops.RequireServedEndpoint(s.dataDir, faulted.Plan.EndpointRoute) },
		Rebuilt: func(ctx context.Context, recovering *labops.Session, reserved reservationCommandResult) error {
			live, err := recovering.RecoveredEndpoint(ctx, authority, reserved, faulted)
			next = live

			return err
		},
	}

	if err := recovery.Run(ctx, faulted); err != nil {
		return nil, err
	}

	if next == nil || next.Plan.EndpointID != endpointID {
		return nil, &recoveryStop{Err: errors.New("the recovery built no route for the endpoint")}
	}

	return next, nil
}

func (s *session) dropLeftover(ctx context.Context, authority *control.ReservationAuthority, profileID, namespace string) error {
	return s.ops().DropLeftover(ctx, recoveryTimings(), authority, profileID, namespace)
}
