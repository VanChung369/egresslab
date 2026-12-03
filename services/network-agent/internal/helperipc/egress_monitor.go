package helperipc

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	egressMonitorInterval = 20 * time.Second
	egressMonitorBudget   = 30 * time.Second
	egressMonitorTick     = time.Second

	// egressMonitorRecheck spaces the checks after one whose source gave no answer.
	egressMonitorRecheck = 2 * time.Second

	monitorLogQueue = 128 // room for every stream's end line ahead of a fault
)

var (
	monitorLogs   = make(chan string, monitorLogQueue)
	monitorLogger sync.Once
)

// logDetached never blocks its caller: a stalled log sink drops lines instead of stopping the
// monitor, a traffic window or the helper's shutdown.
func logDetached(format string, args ...any) {
	monitorLogger.Do(func() {
		go func() {
			for line := range monitorLogs {
				log.Print(line)
			}
		}()
	})

	select {
	case monitorLogs <- fmt.Sprintf(format, args...):
	default:
	}
}

// egressMonitorHealth belongs to the prepared lease's generation. It never renews the original
// evidence or authorization.
type egressMonitorHealth struct {
	observedAt time.Time
	checkedAt  time.Time
	expiresAt  time.Time

	recheckAt time.Time // after a check whose source gave no answer; never extends the health
}

func (h egressMonitorHealth) fresh(now time.Time) bool {
	return freshSince(h.checkedAt, h.observedAt, h.expiresAt, now)
}

// renewBy is the last moment a renewal can start with its whole probe budget before the health
// expires.
func (h egressMonitorHealth) renewBy() time.Time {
	return h.expiresAt.Add(-egressMonitorBudget)
}

// nextDue: one interval after the last check, or earlier at renewBy.
func (h egressMonitorHealth) nextDue() time.Time {
	next := h.checkedAt.Add(egressMonitorInterval)
	if renewal := h.renewBy(); renewal.Before(next) {
		next = renewal
	}

	return next
}

func (h egressMonitorHealth) due(now time.Time) bool {
	return !now.Before(h.nextDue())
}

// MonitorTrafficOverlay lets the proxy streams that the traffic gate admitted keep flowing while a
// monitor check probes (agent.MonitorTrafficOverlay). It admits no new connection.
type MonitorTrafficOverlay struct {
	UID         uint32
	HealthUntil time.Time
	Alive       func() bool
}

type monitorOverlayBackend interface {
	ProbeConfiguredMultiForGenerationWithOverlay(ctx context.Context, namespace, generation string,
		overlay MonitorTrafficOverlay) (MultiProbeObservation, error)
}

// monitorOverlayLocked is offered only for running streams of the monitored reservation, on the
// health they were admitted on, with the UID the keeper got from the helper's configuration. The
// caller holds l.mu, exclusive or shared with the profile's guard.
func (l *LabLifecycle) monitorOverlayLocked(state *profileTunnelState, p *preparedEgressLease, now time.Time) (MonitorTrafficOverlay, bool) {
	if state == nil || state.preparedLease != p {
		return MonitorTrafficOverlay{}, false
	}

	plane := state.proxyPlane.Load()

	if !plane.matchesPreparedLease(p) || plane.uid == 0 || plane.uid == ^uint32(0) || !plane.streaming() ||
		!p.monitor.fresh(now) {
		return MonitorTrafficOverlay{}, false
	}

	// A helper-wide block ends the overlay too.
	alive := func() bool { return l.safety.allowsAuthorization() && plane.streaming() }

	return MonitorTrafficOverlay{UID: plane.uid, HealthUntil: p.monitor.expiresAt, Alive: alive}, true
}

// monitorDueLocked: while the reservation's plane has work (streams, a dial in flight, or requests
// waiting for a window), the check is due as soon as no traffic window may open any more
// (trafficWindowMinHealth before renewBy), so that the overlay follows the last window instead of
// leaving the streams without a gate until the routine interval, and a waiting request gets its next
// window sooner; a pause of several seconds sets TCP's retransmission back off further. Only running
// streams get the overlay (monitorOverlayLocked). The caller holds l.mu,
// exclusive or shared with the profile's guard. A check that itself ended past that point leaves no
// window to follow, and goes by the routine schedule.
func (l *LabLifecycle) monitorDueLocked(state *profileTunnelState, p *preparedEgressLease, now time.Time) bool {
	// After a check without an answer, the next one is due at its recheck, streams or not.
	if !p.monitor.recheckAt.IsZero() {
		return !now.Before(p.monitor.recheckAt)
	}

	if p.monitor.due(now) {
		return true
	}

	windowsEnd := p.monitor.renewBy().Add(-trafficWindowMinHealth)
	plane := state.proxyPlane.Load()

	return plane.matchesPreparedLease(p) && plane.needsTrafficWindow() &&
		p.monitor.checkedAt.Before(windowsEnd) && !now.Before(windowsEnd)
}

// probeMonitoredGenerationLocked runs the monitor's probe, with the overlay when there is one and the
// backend supports it. The caller holds l.mu, exclusive or shared with the profile's guard.
func (l *LabLifecycle) probeMonitoredGenerationLocked(ctx context.Context, state *profileTunnelState,
	p *preparedEgressLease, namespace, generation string) (MultiProbeObservation, error) {
	if overlay, ok := l.monitorOverlayLocked(state, p, time.Now()); ok {
		if backend, supported := l.generationProbes.(monitorOverlayBackend); supported {
			return backend.ProbeConfiguredMultiForGenerationWithOverlay(ctx, namespace, generation, overlay)
		}
	}

	return l.generationProbes.ProbeConfiguredMultiForGeneration(ctx, namespace, generation)
}

// faultMonitoredTunnelLocked faults the lab and removes its tunnel. Only a confirmed cleanup
// retires the generation; the durable hold stays with the controller. The caller holds l.mu,
// exclusive or shared with the profile's guard.
func (l *LabLifecycle) faultMonitoredTunnelLocked(lab LabInfo, cause error) error {
	if l.safety.hasLostOwnership() {
		return errors.Join(errLabUncertain, cause)
	}

	lab.State = LabFaulted
	l.labs.set(lab.ProfileID, lab)

	cleanupCtx, cancel := context.WithTimeout(context.Background(), tunnelCleanupTimeout)
	defer cancel()

	if cleanupErr := l.clearTunnelLocked(cleanupCtx, lab); cleanupErr != nil {
		return errors.Join(errLabUncertain, cause, cleanupErr)
	}

	return fmt.Errorf("%w: egress monitor: %v", errLabFaulted, cause)
}

// monitorPreparedOnce runs one dispatch and waits for its checks; tests use it, the helper's monitor
// does not. A busy profile is skipped and renews nothing; one profile's fault stops no other check.
func (l *LabLifecycle) monitorPreparedOnce(ctx context.Context) error {
	var (
		scheduler egressMonitorScheduler
		mu        sync.Mutex
		faults    error
	)

	err := scheduler.dispatch(ctx, l, func(_ string, err error) {
		mu.Lock()
		defer mu.Unlock()

		faults = errors.Join(faults, err)
	})

	scheduler.wait()

	return errors.Join(err, faults)
}

func (l *LabLifecycle) monitorProfilePreparedOnce(ctx context.Context, state *profileTunnelState) (*PreparedLeaseInfo, error) {
	if l == nil || state == nil || ctx.Err() != nil || l.safety.isClosed() {
		return nil, nil
	}

	// Shared: each profile's check holds its own guard, beside other profiles' operations.
	release, acquired := l.tryLockProfileOperationMode(state.tunnelProfile, profileOperationMonitor)
	if !acquired {
		return nil, nil
	}
	defer release()

	return l.monitorProfilePreparedLocked(ctx, state)
}

// A divergence is shared, not one profile's: confirmed under l.mu's read lock, then phase one of the
// containment; the last holder of l.mu finalizes it.
func (l *LabLifecycle) containMonitorRegistryDivergence(ctx context.Context) error {
	if ctx.Err() != nil || l.safety.isClosed() || !l.mu.TryRLock() {
		return nil
	}
	defer l.unlockSharedCoordinator()

	if ctx.Err() != nil || l.safety.isClosed() {
		return nil
	}

	if err := l.tunnelStates.validateLocked(); err != nil {
		return l.requestOwnershipContainmentLocked()
	}

	return nil
}

// monitorProfilePreparedLocked checks state's prepared lease. The caller holds l.mu, exclusive or
// shared with the profile's guard. Under quarantine it renews and schedules nothing.
func (l *LabLifecycle) monitorProfilePreparedLocked(ctx context.Context, state *profileTunnelState) (*PreparedLeaseInfo, error) {
	if l.safety.isClosed() || ctx.Err() != nil {
		return nil, nil
	}

	if l.safety.hasLostOwnership() {
		return nil, errLabUncertain
	}

	if err := l.tunnelStates.validateLocked(); err != nil {
		return nil, l.requestOwnershipContainmentLocked()
	}

	if state == nil {
		return nil, nil
	}

	// A late check leaves a newer attempt alone, even one with the same profile and namespace.
	if registered, exists := l.tunnelStates.getLocked(state.tunnelProfile); !exists || registered != state {
		return nil, nil
	}

	p := state.preparedLease
	if p == nil {
		return nil, nil
	}

	lab, err := l.preparedOwnerLocked(state, p)
	if err != nil {
		return nil, l.refusePreparedOwnerLocked(state, err)
	}

	fail := func(err error) (*PreparedLeaseInfo, error) {
		return nil, l.faultMonitoredTunnelLocked(lab, err)
	}

	if l.safety.creationBlocked() || lab.State != LabTunnelConfigured || l.generationProbes == nil || l.multiProbes == nil ||
		!p.info.valid() {
		return fail(errLabUncertain)
	}

	revocation, err := preparedRevocationIntent(p)
	if err != nil {
		return fail(errLabUncertain)
	}

	// Yields to its own reservation's waiting release, renewing nothing.
	if l.proxyReleases.waiting(revocation) {
		return nil, nil
	}

	now := time.Now()

	if !p.monitor.fresh(now) {
		return fail(errors.New("monitor health expired"))
	}

	if !l.monitorDueLocked(state, p, now) {
		return nil, nil
	}

	generation, err := l.currentGenerationLocked(lab)
	if err != nil {
		return fail(err)
	}

	if generation != p.info.TunnelGeneration || state.candidateGenerationContradicted {
		return fail(errors.New("tunnel generation changed"))
	}

	pin, err := l.multiProbes.MultiProbePolicyPin()
	if err != nil {
		return fail(err)
	}

	if pin.String() != p.info.IdentIPv4 {
		return fail(errors.New("probe policy changed"))
	}

	expected, err := helperauth.NewGenerationProbeIntent(p.info.ProfileID, p.info.Namespace, p.info.IdentIPv4,
		p.info.TunnelGeneration)
	if err != nil {
		return fail(err)
	}

	startedAt := time.Now()

	// A renewal must complete before the previous health expires.
	deadline := startedAt.Add(egressMonitorBudget)
	if p.monitor.expiresAt.Before(deadline) {
		deadline = p.monitor.expiresAt
	}

	if !p.monitor.fresh(startedAt) || !startedAt.Before(deadline) {
		return fail(errors.New("monitor deadline expired"))
	}

	probeCtx, cancel := context.WithDeadline(ctx, deadline)

	if err := l.safety.authorizationError(); err != nil {
		cancel()
		return nil, err
	}

	observation, err := l.probeMonitoredGenerationLocked(probeCtx, state, p, lab.Namespace, expected.TunnelGeneration)
	probeErr := probeCtx.Err()
	cancel()

	// A containment or block during the probe: nothing renewed, nothing faulted here.
	if safetyErr := l.safety.authorizationError(); safetyErr != nil {
		return nil, errors.Join(safetyErr, err)
	}

	finishedAt := time.Now()

	if err != nil && errors.Is(err, ErrProbeSourceUnavailable) && probeErr == nil {
		return nil, l.monitorUnansweredLocked(ctx, state, p, lab, expected.TunnelGeneration, deadline, err)
	}

	if err != nil {
		return fail(err)
	}

	if probeErr != nil {
		return fail(probeErr)
	}

	if observation.TunnelGeneration != expected.TunnelGeneration {
		if observation.TunnelGeneration != "" {
			state.candidateGenerationContradicted = true
		}

		return fail(errors.New("observation generation mismatch"))
	}

	if observation.IPv4 != p.info.IPv4 {
		return fail(errors.New("reserved egress IP changed"))
	}

	info := MultiProbeInfo{ProfileID: lab.ProfileID, Namespace: lab.Namespace, MultiProbeObservation: observation}

	if !validMultiProbeObservation(&info, &expected) {
		return fail(errors.New("invalid monitor observation"))
	}

	// A step widens the time check by its own size only; a step alone then renews nothing.
	stable := l.attemptClockStable(startedAt, finishedAt)

	var step time.Duration
	if !stable {
		step = wallClockStep(startedAt, finishedAt)
	}

	if !multiProbeWithinAcross(&info, startedAt, finishedAt, step) {
		return fail(errors.New("invalid monitor observation"))
	}

	if !stable {
		return nil, l.monitorUnansweredLocked(ctx, state, p, lab, expected.TunnelGeneration, deadline, errClockStepped)
	}

	current, err := l.currentGenerationLocked(lab)
	if err != nil {
		return fail(err)
	}

	if current != expected.TunnelGeneration || state.candidateGenerationContradicted {
		return fail(errors.New("generation changed during monitor"))
	}

	checkedAt := time.Now()

	if !l.attemptClockStable(startedAt, checkedAt) || !l.attemptClockStable(finishedAt, checkedAt) {
		return nil, l.monitorUnansweredLocked(ctx, state, p, lab, expected.TunnelGeneration, deadline, errClockStepped)
	}

	age := checkedAt.Sub(observation.ObservedAt)

	if !p.monitor.fresh(checkedAt) || !checkedAt.Before(deadline) || age < 0 || age >= verifiedProbeEvidenceTTL {
		return fail(errors.New("monitor renewal expired"))
	}

	expiresAt := startedAt.Add(verifiedProbeEvidenceTTL)
	if observedDeadline := checkedAt.Add(verifiedProbeEvidenceTTL - age); observedDeadline.Before(expiresAt) {
		expiresAt = observedDeadline
	}

	// A check whose context ended renews nothing, even after a valid probe.
	err = l.safety.commitAuthorization(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}

		p.monitor = egressMonitorHealth{observedAt: observation.ObservedAt, checkedAt: checkedAt, expiresAt: expiresAt}

		return nil
	})
	if err != nil {
		return nil, err
	}

	renewed := p.info

	return &renewed, nil
}

// monitorUnansweredLocked: a source gave no answer, or the wall clock stepped during the check, and
// the backend verified the tunnel unchanged. Nothing is renewed: the health keeps its expiry, which
// still cuts the tunnel if no check succeeds before it, and the check runs again after
// egressMonitorRecheck. The caller holds l.mu, exclusive or shared with the profile's guard.
func (l *LabLifecycle) monitorUnansweredLocked(ctx context.Context, state *profileTunnelState, p *preparedEgressLease,
	lab LabInfo, generation string, deadline time.Time, cause error) error {
	current, err := l.currentGenerationLocked(lab)
	if err != nil {
		return l.faultMonitoredTunnelLocked(lab, err)
	}

	if current != generation || state.candidateGenerationContradicted {
		return l.faultMonitoredTunnelLocked(lab, errors.New("generation changed during monitor"))
	}

	now := time.Now()

	if !p.monitor.fresh(now) || !now.Before(deadline) {
		return l.faultMonitoredTunnelLocked(lab, errors.Join(cause, errors.New("monitor health expired")))
	}

	if err := l.safety.commitAuthorization(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}

		p.monitor.recheckAt = now.Add(egressMonitorRecheck)

		return nil
	}); err != nil {
		return err
	}

	logDetached("Egress monitor: %v; health not renewed, %s left", cause, p.monitor.expiresAt.Sub(now).Round(time.Second))

	return nil
}

// RunEgressMonitor runs until ctx ends. Only the helper's startup owns it. It ticks every second
// but probes only when the health is due.
func (l *LabLifecycle) RunEgressMonitor(ctx context.Context) {
	ticker := time.NewTicker(egressMonitorTick)
	defer ticker.Stop()

	l.runEgressMonitor(ctx, ticker.C)
}

// runEgressMonitor dispatches on every tick and returns only after every check it started ended.
func (l *LabLifecycle) runEgressMonitor(ctx context.Context, ticks <-chan time.Time) {
	if l == nil {
		return
	}

	ctx, cancel := context.WithCancel(ctx)

	var scheduler egressMonitorScheduler

	defer func() {
		cancel()
		scheduler.wait()
	}()

	report := func(profileID string, err error) {
		if err != nil {
			logDetached("Egress monitor fault: profile=%s: %v", profileID, err)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return

		case _, ok := <-ticks:
			if !ok || ctx.Err() != nil || l.safety.isClosed() {
				return
			}

			if err := scheduler.dispatch(ctx, l, report); err != nil {
				logDetached("Egress monitor fault: %v", err)
			}
		}
	}
}
