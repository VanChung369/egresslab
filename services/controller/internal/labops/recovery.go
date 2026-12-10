package labops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type RecoveryTimings struct {
	Poll          time.Duration // between reads of the served lab
	Unreadable    int           // consecutive unreadable reads before the route is given up
	ReadBusyLimit time.Duration // reads answered busy for this long give the route up
	Backoff       time.Duration // after a failed attempt, doubled up to MaxBackoff
	MaxBackoff    time.Duration
	Probes        int // probe attempts per new tunnel while a source gives no answer
	ProbeGap      time.Duration
	Releases      int           // release or reserve attempts while the journal is busy or the release unconfirmed
	ReleaseGap    time.Duration // doubled after each release, so the helper's tunnel cleanup can finish
	OpTimeout     time.Duration // per recovery step
	BusyWait      time.Duration // an explicit LAB_BUSY from another profile's operation is retried this long
	BusyGap       time.Duration
	BindingWait   time.Duration // for the profile's binding lock, through another holder's helper call

	// RouteAttemptLimit ends a Double-hop rebuild attempt, its binding wait included: the operation gate
	// is held no longer.
	RouteAttemptLimit time.Duration
}

func DefaultRecoveryTimings() RecoveryTimings {
	return RecoveryTimings{
		Poll: 5 * time.Second, Unreadable: 3, ReadBusyLimit: 150 * time.Second,
		Backoff: 30 * time.Second, MaxBackoff: 5 * time.Minute,
		Probes: 4, ProbeGap: 5 * time.Second,
		Releases: 6, ReleaseGap: time.Second,
		OpTimeout: OpBound,
		BusyWait:  DefaultLeaseBusyWait, BusyGap: 250 * time.Millisecond,
		BindingWait: DefaultLongBindingWait, RouteAttemptLimit: RouteAttemptLimit,
	}
}

var (
	ErrRouteFaulted         = errors.New("the served route's lab faulted")
	ErrAddressChanged       = errors.New("the recovered route has another address")
	ErrRecoverySnapshotBusy = errors.New("recovery snapshot busy")
	ErrRecoveryExceeded     = errors.New("automatic recovery attempts exhausted")
)

// RecoveryStop is an outcome the route may not recover from.
type RecoveryStop struct{ Err error }

func (e *RecoveryStop) Error() string { return e.Err.Error() }
func (e *RecoveryStop) Unwrap() error { return e.Err }

// ReleaseAgain: release outcomes that release-egress documents as "confirm with a new release". A
// busy journal comes from another reader of it; an unconfirmed revocation from the helper still
// cleaning up the tunnel it faulted (it reports the fault first); an unconfirmed release from a
// durable write after a confirmed retirement. The helper confirms only a generation really retired.
var ReleaseAgain = map[string]bool{
	CodeReservationBusy: true, CodeReservationReleaseUnconfirmed: true, CodeLeaseRevocationUnconfirmed: true,
}

// RecoveryTerminal: outcomes after which nothing may be retried automatically.
func RecoveryTerminal(err error) bool {
	var stop *RecoveryStop
	if errors.As(err, &stop) {
		return true
	}

	switch labruntime.ErrorCode(err) {
	case labruntime.CodeStateUncertain, labruntime.CodeRuntimeUntrusted, labruntime.CodeOwnershipMismatch,
		labruntime.CodeAuthorizationDenied, labruntime.CodeLabLimit, CodeLeasePreparationUnconfirmed, CodeReservationJournalCorrupt,
		CodeReservationAuthorityMismatch, CodeReservationUnavailable, CodeReservationLimit, CodeReservationHeld,
		CodeReservationReleaseUnconfirmed, CodeLeaseRevocationUnconfirmed, CodeRuntimeMaintenancePending,
		CodeRuntimeMaintenanceInvalid:
		return true
	}

	return false
}

// RetryRecoveryContention runs again only on an explicit busy answer, for up to BusyWait from the
// first one; then the recovery stops and leaves what it holds. Only for operations whose busy answer
// never follows a completed mutation, so a retry never repeats one that succeeded.
func RetryRecoveryContention[T any](ctx context.Context, t RecoveryTimings, retryJournal bool, run func() (T, error)) (T, error) {
	var (
		result   T
		deadline time.Time
		busy     error
	)

	for {
		if err := ctx.Err(); err != nil {
			return result, &RecoveryStop{err}
		}

		// Reported as the busy answer, never as a deadline: a context error reads as an interruption.
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return result, &RecoveryStop{fmt.Errorf("recovery remained busy: %w", busy)}
		}

		value, err := run()
		result = value

		if err == nil {
			return result, nil
		}

		if RecoveryTerminal(err) {
			return result, err
		}

		code := labruntime.ErrorCode(err)
		if code != labruntime.CodeLabBusy && (!retryJournal || code != CodeReservationBusy) {
			return result, err
		}

		busy = err

		if deadline.IsZero() {
			deadline = time.Now().Add(t.BusyWait)
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return result, &RecoveryStop{fmt.Errorf("recovery remained busy: %w", err)}
		}

		if err := sleep(ctx, min(t.BusyGap, remaining)); err != nil {
			return result, &RecoveryStop{err}
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// RouteState reads the served lab's state from the helper that prepared its hold. Another helper
// epoch, runtime or key, or a missing lab, is a RecoveryStop; a failed read may be transient.
func (s *Session) RouteState(ctx context.Context, plan EndpointPlan) (string, error) {
	transport := s.Provider.Transport()

	readCtx, cancel := context.WithTimeout(ctx, ProxySetupTimeout)
	defer cancel()

	info, err := transport.HelperInfo(readCtx)
	if err != nil {
		return "", err
	}

	if !info.Valid() || !info.AuthorizationConfigured || info.RuntimeID != plan.Owner.RuntimeID ||
		info.HelperID != plan.Owner.HelperEpoch || info.PublicKeySHA256 != plan.PublicKeySHA256 {
		return "", &RecoveryStop{labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the helper that prepared the reservation is gone; release it with recover-egress after a reboot")}
	}
	if plan.DoubleHop && info.Interface < control.LabRouteTrafficInterface {
		return "", &RecoveryStop{labruntime.Errorf(labruntime.CodeOperationDisabled, "double-hop traffic is no longer provisioned")}
	}

	labs, err := transport.ListLabs(readCtx)
	if err != nil {
		if labruntime.ErrorCode(err) == labruntime.CodeLabBusy {
			return "", errors.Join(ErrRecoverySnapshotBusy, err)
		}

		return "", err
	}

	for _, lab := range labs {
		if lab.ProfileID == plan.ProfileID {
			if lab.Namespace != plan.Owner.Namespace {
				return "", &RecoveryStop{labruntime.Errorf(labruntime.CodeOwnershipMismatch, "the profile's lab changed")}
			}
			if plan.DoubleHop && lab.Topology != control.TopologyDoubleHop {
				return "", &RecoveryStop{labruntime.Errorf(labruntime.CodeOwnershipMismatch, "the served route topology changed")}
			}

			return lab.State, nil
		}
	}

	return "", &RecoveryStop{labruntime.Errorf(labruntime.CodeLabNotFound, "the served lab is gone")}
}

// WatchRoute reads the served lab every Poll. It returns nil once ctx ends, ErrRouteFaulted once the
// helper reports the lab faulted, and any other error when the route may not be watched further.
func (s *Session) WatchRoute(ctx context.Context, t RecoveryTimings, plan EndpointPlan) error {
	unreadable := 0

	var busySince time.Time

	tick := time.NewTicker(t.Poll)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}

		state, err := s.RouteState(ctx, plan)

		var terminal *RecoveryStop
		if errors.As(err, &terminal) {
			return err
		}

		// The helper answered, busy with another operation: not unreadable, but not for ever.
		if errors.Is(err, ErrRecoverySnapshotBusy) {
			if busySince.IsZero() {
				busySince = time.Now()
			}

			if time.Since(busySince) >= t.ReadBusyLimit {
				return fmt.Errorf("route state remained busy: %w", err)
			}

			continue
		}

		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			if unreadable++; unreadable >= t.Unreadable {
				return fmt.Errorf("route unreadable: %w", err)
			}

			continue
		}

		unreadable, busySince = 0, time.Time{}

		switch state {
		case control.LabTunnelConfigured:
			continue
		case control.LabFaulted:
			return ErrRouteFaulted
		default:
			return fmt.Errorf("lab is %s: automatic recovery only follows a fault", state)
		}
	}
}

func (s *Session) operation(ctx context.Context, t RecoveryTimings) (*Session, context.CancelFunc) {
	return s.bounded(ctx, t.OpTimeout)
}

// Recovery rebuilds every endpoint of the profile served on the faulted hold on the new one.
type Recovery struct {
	Session   *Session // on the runtime of the faulted hold
	Timings   RecoveryTimings
	Authority *control.ReservationAuthority
	Policy    RecoveryPolicy
	Budget    *RecoveryBudget
	Log       func(format string, args ...any)

	// Release releases the faulted hold; nil is ReleaseEgress.
	Release func(op *Session, reservationID string) (ReleaseResult, error)

	// Exclusive runs each phase that changes the runtime, the release and each attempt with its
	// cleanup, apart from anything else of the caller's that does; nil runs it as it is.
	Exclusive func(ctx context.Context, phase string, run func() error) error
	// Checkpoint records later phases within an exclusive Double-hop attempt.
	Checkpoint func(name string, mutating bool) error
	// RecordAttempt persists the budget use before an attempt's first runtime mutation.
	RecordAttempt func(used, limit int) error

	// Preflight checks, under the binding lock and before a lab is made, that the served endpoints
	// are still those the recovery was approved for.
	Preflight func() error

	// Rebuilt re-verifies and builds every served endpoint on the new hold, under the binding lock.
	// Any error stops the recovery and leaves the hold; it must be a RecoveryStop.
	Rebuilt func(ctx context.Context, s *Session, reserved ReserveResult) error
}

func (r *Recovery) log(format string, args ...any) {
	if r.Log != nil {
		r.Log(format, args...)
	}
}

func (r *Recovery) exclusive(ctx context.Context, phase string, run func() error) error {
	if r.Exclusive == nil {
		return run()
	}

	return r.Exclusive(ctx, phase, run)
}

func windowNote(window time.Duration) string {
	if window == 0 {
		return ""
	}

	return " in the last " + window.String()
}

// Run releases the faulted hold before it builds a new route. Any release failure, uncertain state or
// exhausted budget stops it, leaving what it holds; every step acts only on the faulted hold's helper.
func (r *Recovery) Run(ctx context.Context, faulted *EndpointLive) error {
	if faulted == nil {
		return &RecoveryStop{control.ErrValidation}
	}
	if faulted.Plan.DoubleHop {
		return &RecoveryStop{errors.New("double-hop requires full-route recovery")}
	}

	s := *r.Session
	s.ExpectHelper = faulted.Plan.Owner.HelperEpoch
	profileID := faulted.Plan.ProfileID

	if err := r.exclusive(ctx, "release", func() error {
		released, err := s.releaseFaulted(ctx, r, faulted.Plan.ReservationID)
		if err != nil {
			return fmt.Errorf("release of the faulted hold: %w", err)
		}

		if !released.RevokedLease.GenerationRetired {
			return errors.New("the faulted hold was released without a retired generation")
		}

		r.log("faulted hold released")

		if err := s.DropLeftover(ctx, r.Timings, r.Authority, profileID, faulted.Plan.Owner.Namespace); err != nil {
			return fmt.Errorf("delete the faulted lab: %w", err)
		}

		return nil
	}); err != nil {
		return err
	}

	backoff := r.Timings.Backoff

	for {
		now := time.Now()
		if r.Budget.Exhausted(now) {
			return ErrRecoveryExceeded
		}

		r.Budget.Spend(now)

		var failed error

		if err := r.exclusive(ctx, "attempt", func() error {
			if r.RecordAttempt != nil {
				if err := r.RecordAttempt(r.Budget.Used(now), r.Budget.Limit()); err != nil {
					return err
				}
			}

			namespace, err := s.recoveryAttempt(ctx, r, faulted)
			if err == nil || RecoveryTerminal(err) || ctx.Err() != nil {
				return err
			}

			failed = err

			r.log("attempt %d of %d%s failed: %v", r.Budget.Used(time.Now()), r.Budget.Limit(), windowNote(r.Budget.Window()), err)

			// At once, not after the backoff: the lab this attempt left must not outlive it.
			if namespace != "" {
				return s.DropLeftover(ctx, r.Timings, r.Authority, profileID, namespace)
			}

			return nil
		}); err != nil {
			return err
		}

		if failed == nil {
			return nil
		}

		// No attempt left even after the backoff: stop now, not after refusing connections meanwhile.
		if r.Budget.Exhausted(time.Now().Add(backoff)) {
			return ErrRecoveryExceeded
		}

		if err := sleep(ctx, backoff); err != nil {
			return err
		}

		if backoff *= 2; backoff > r.Timings.MaxBackoff {
			backoff = r.Timings.MaxBackoff
		}
	}
}

func (s *Session) releaseFaulted(ctx context.Context, r *Recovery, reservationID string) (ReleaseResult, error) {
	release := r.Release
	if release == nil {
		release = (*Session).ReleaseEgress
	}

	for i := 1; ; i++ {
		op, cancel := s.operation(ctx, r.Timings)
		released, err := release(op, reservationID)
		cancel()

		code := labruntime.ErrorCode(err)
		if err == nil || !ReleaseAgain[code] || i >= r.Timings.Releases {
			return released, err
		}

		r.log("release attempt %d unconfirmed (%s); asking again", i, code)

		if err := sleep(ctx, r.Timings.ReleaseGap<<(i-1)); err != nil {
			return ReleaseResult{}, err
		}
	}
}

// DropLeftover deletes the profile's own lab, the faulted one or one a failed attempt left, unless a
// hold for the profile appeared meanwhile: that lab may then carry someone else's reservation.
func (s *Session) DropLeftover(ctx context.Context, t RecoveryTimings, authority *control.ReservationAuthority,
	profileID, namespace string) error {
	op, cancel := s.operation(ctx, t)
	defer cancel()

	_, err := RetryRecoveryContention(op.Ctx, t, true, func() (control.LabInfo, error) {
		// Before every try: a hold may appear while the helper was busy.
		holds, err := authority.List()
		if err != nil {
			return control.LabInfo{}, ReservationError(err)
		}

		for _, hold := range holds {
			if hold.Owner.ProfileID == profileID {
				return control.LabInfo{}, &RecoveryStop{fmt.Errorf("a hold for the profile exists (%s); its lab is left", hold.ID)}
			}
		}

		return op.DeleteLab(profileID, namespace)
	})
	if err != nil {
		return &RecoveryStop{fmt.Errorf("delete lab: %w", err)}
	}

	return nil
}

// recoveryAttempt applies the address policy before any hold is made. It returns the namespace it
// leaves behind on failure.
func (s *Session) recoveryAttempt(ctx context.Context, r *Recovery, faulted *EndpointLive) (string, error) {
	profileID := faulted.Plan.ProfileID

	// The binding lock first, outside the operation's timeout: a manual command of the profile may
	// hold it through its helper call, and waiting for it must not eat the rebuild's time. Held for
	// the whole attempt, so nothing creates, verifies, deletes or unbinds for the profile meanwhile,
	// and the preflight after it reads the endpoints and their binding as they are now.
	unlock, err := s.LockBinding(ctx, profileID, r.Timings.BindingWait)
	if err != nil {
		return "", err
	}
	defer unlock()

	if r.Preflight != nil {
		if err := r.Preflight(); err != nil {
			return "", err
		}
	}

	if err := s.requireRecoveringHelper(ctx, faulted.Plan); err != nil {
		return "", err
	}

	op, cancel := s.operation(ctx, r.Timings)
	defer cancel()

	lab, err := RetryRecoveryContention(op.Ctx, r.Timings, false, func() (control.LabInfo, error) {
		return op.CreateLabForRecovery(profileID)
	})
	if err != nil {
		// A lab created without its record is still this attempt's to drop.
		return lab.Namespace, fmt.Errorf("create lab: %w", err)
	}

	namespace := lab.Namespace

	stage, err := op.StageInfo(profileID)
	if err != nil {
		return namespace, fmt.Errorf("stage: %w", err)
	}

	if _, err := RetryRecoveryContention(op.Ctx, r.Timings, false, func() (control.LabInfo, error) {
		return op.connectTunnel(profileID, namespace, stage.StageID, "")
	}); err != nil {
		return namespace, fmt.Errorf("connect tunnel: %w", err)
	}

	var probe control.LabMultiProbeInfo

	for i := 1; ; i++ {
		probe, err = RetryRecoveryContention(op.Ctx, r.Timings, false, func() (control.LabMultiProbeInfo, error) {
			return op.ProbeEgressMulti(profileID, namespace)
		})
		if err == nil {
			break
		}

		if labruntime.ErrorCode(err) != labruntime.CodeEvidenceUnavailable || i >= r.Timings.Probes {
			return namespace, fmt.Errorf("probe: %w", err)
		}

		if err := sleep(ctx, r.Timings.ProbeGap); err != nil {
			return namespace, err
		}
	}

	// Before any hold: a different address costs no reservation.
	if r.Policy.SameIP && probe.IPv4 != faulted.Hold.IPv4 {
		return namespace, ErrAddressChanged
	}

	// Another reader of the journal can make it busy; a new reserve runs its own verification, and the
	// helper drops the earlier attempt's evidence.
	var reserved ReserveResult

	for i := 1; ; i++ {
		reserved, err = RetryRecoveryContention(op.Ctx, r.Timings, false, func() (ReserveResult, error) {
			return op.ReserveEgress(profileID, namespace)
		})
		if err == nil {
			break
		}

		if labruntime.ErrorCode(err) != CodeReservationBusy || i >= r.Timings.Releases {
			return namespace, fmt.Errorf("reserve: %w", err)
		}

		if err := sleep(ctx, r.Timings.ReleaseGap); err != nil {
			return namespace, err
		}
	}

	r.log("new hold %s prepared", reserved.Reservation.ID)

	if r.Policy.SameIP && reserved.Reservation.IPv4 != faulted.Hold.IPv4 {
		if _, err := op.ReleaseEgress(reserved.Reservation.ID); err != nil {
			return namespace, &RecoveryStop{fmt.Errorf("release of a hold with another address: %w", err)}
		}

		return namespace, ErrAddressChanged
	}

	if err := r.Rebuilt(ctx, s, reserved); err != nil {
		return namespace, err
	}

	return "", nil
}

func (s *Session) requireRecoveringHelper(ctx context.Context, plan EndpointPlan) error {
	readCtx, cancel := context.WithTimeout(ctx, ProxySetupTimeout)
	info, err := s.Provider.Transport().HelperInfo(readCtx)
	cancel()

	if err != nil {
		return fmt.Errorf("helper: %w", err)
	}

	if !info.Valid() || !info.AuthorizationConfigured || info.RuntimeID != plan.Owner.RuntimeID ||
		info.HelperID != plan.Owner.HelperEpoch || info.PublicKeySHA256 != plan.PublicKeySHA256 {
		return &RecoveryStop{labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "the helper changed during the recovery")}
	}

	return nil
}

// SameServedEndpoint: what a recovery may not change. The listener keeps the port and protocol it
// started with, so a route stored with others would no longer describe it; the namespace and the
// helper epoch are what a recovery replaces.
func SameServedEndpoint(a, b EndpointRoute) bool {
	return a.EndpointID == b.EndpointID && a.Protocol == b.Protocol && a.Port == b.Port && a.ProfileID == b.ProfileID &&
		a.RuntimeID == b.RuntimeID && a.Provider == b.Provider && a.Target == b.Target && a.PublicKeySHA256 == b.PublicKeySHA256 &&
		a.DoubleHop == b.DoubleHop
}

func RequireServedEndpoint(dataDir string, served EndpointRoute) error {
	route, err := ReadEndpointRoute(dataDir, served.EndpointID)
	if err != nil {
		return &RecoveryStop{fmt.Errorf("endpoint: %w", err)}
	}

	if !SameServedEndpoint(route, served) {
		return &RecoveryStop{errors.New("the endpoint or its runtime changed")}
	}

	return nil
}

func (s *Session) RecoveredEndpoint(ctx context.Context, authority *control.ReservationAuthority, reserved ReserveResult,
	faulted *EndpointLive) (*EndpointLive, error) {
	if faulted == nil {
		return nil, &RecoveryStop{control.ErrValidation}
	}
	if faulted.Plan.DoubleHop {
		return s.recoveredDoubleHopEndpoint(ctx, authority, reserved, faulted)
	}
	endpointID := faulted.Plan.EndpointID

	plan, err := ReadEndpointPlan(s.DataDir, endpointID, authority)
	if err != nil {
		return nil, &RecoveryStop{fmt.Errorf("read the recovered route: %w", err)}
	}

	if plan.ReservationID != reserved.Reservation.ID || plan.Owner.HelperEpoch != faulted.Plan.Owner.HelperEpoch {
		return nil, &RecoveryStop{errors.New("the recovered route names another hold or helper")}
	}

	if !SameServedEndpoint(plan.EndpointRoute, faulted.Plan.EndpointRoute) {
		return nil, &RecoveryStop{errors.New("the endpoint or its runtime changed")}
	}

	if err := s.RequirePreparingHelper(ctx, plan.Owner, plan.PublicKeySHA256); err != nil {
		return nil, &RecoveryStop{err}
	}

	live, err := s.EndpointLive(endpointID, plan, authority)
	if err != nil {
		return nil, &RecoveryStop{err}
	}

	return live, nil
}
