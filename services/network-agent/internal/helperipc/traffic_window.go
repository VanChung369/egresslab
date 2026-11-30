package helperipc

import (
	"context"
	"errors"
	"net/netip"
	"time"
)

// trafficWindowMinHealth covers the kernel timeout, the close budget and the backend's checks
// before the gate opens.
const trafficWindowMinHealth = 14 * time.Second

// ErrTrafficWindowTooLate: the backend found too little health left before it opened anything.
var ErrTrafficWindowTooLate = errors.New("too little monitoring health left for a traffic window")

type trafficWindowBackend interface {
	WithTrafficWindow(
		ctx context.Context,
		namespace, generation string,
		expectedIP netip.Addr,
		uid uint32,
		healthUntil time.Time,
		run func(context.Context) error,
	) error
}

// WithPreparedTrafficWindow opens the kernel-timed data-plane gate for the prepared reservation's
// exact generation and address, only on fresh monitoring health, and never past the monitor's
// renewal deadline: windows chain through the check interval, and a due check goes first. It is
// reserved for the trusted data plane: uid comes from local provisioning, never from an application
// or IPC request. A failed window faults the tunnel; the durable hold stays.
func (l *LabLifecycle) WithPreparedTrafficWindow(
	ctx context.Context,
	reservationID string,
	uid uint32,
	run func(context.Context) error,
) error {
	return l.withPreparedTrafficWindow(ctx, nil, nil, reservationID, uid, run)
}

// withProfileTrafficWindow is WithPreparedTrafficWindow bound to the attempt and plane of the keeper
// that asks: an older keeper is refused without faulting the current attempt.
func (l *LabLifecycle) withProfileTrafficWindow(
	ctx context.Context,
	state *profileTunnelState,
	plane *proxyPlane,
	uid uint32,
	run func(context.Context) error,
) error {
	if state == nil || plane == nil {
		return errLabInvalid
	}

	return l.withPreparedTrafficWindow(ctx, state, plane, plane.reservationID, uid, run)
}

func (l *LabLifecycle) withPreparedTrafficWindow(
	ctx context.Context,
	expectedState *profileTunnelState,
	expectedPlane *proxyPlane,
	reservationID string,
	uid uint32,
	run func(context.Context) error,
) error {
	if l == nil || ctx.Err() != nil || uid == 0 || uid == ^uint32(0) || run == nil {
		return errLabInvalid
	}

	if !l.mu.TryLock() {
		return errLabBusy
	}
	defer l.mu.Unlock()

	l.labs.settle(true)
	defer l.labs.settle(false)

	if l.safety.isClosed() {
		return errLabAuthorization
	}

	states, err := l.tunnelStates.validatedStatesLocked()
	if err != nil {
		return l.containPreparedOwnershipLocked()
	}

	var state *profileTunnelState

	if expectedState != nil {
		// The keeper's own attempt, never another with the same profile.
		registered, exists := l.tunnelStates.getLocked(expectedState.tunnelProfile)
		if !exists || registered != expectedState {
			return errLabAuthorization
		}

		state = registered
	} else {
		// The exported entry point names only a reservation; one that two attempts hold is refused.
		for _, candidate := range states {
			if p := candidate.preparedLease; p == nil || p.info.ReservationID != reservationID {
				continue
			}

			if state != nil {
				return errLabAuthorization
			}

			state = candidate
		}
	}

	if state == nil {
		return errLabAuthorization
	}

	p := state.preparedLease
	if p == nil || p.info.ReservationID != reservationID {
		return errLabAuthorization
	}

	lab, err := l.preparedOwnerLocked(state, p)
	if err != nil {
		return l.refusePreparedOwnerLocked(state, err)
	}

	if expectedPlane != nil && (state.proxyPlane.Load() != expectedPlane || !expectedPlane.matchesPreparedLease(p) ||
		expectedPlane.ctx.Err() != nil || expectedPlane.uid != uid) {
		return errLabAuthorization
	}

	if l.safety.creationBlocked() || lab.State != LabTunnelConfigured || !p.info.valid() {
		return l.faultMonitoredTunnelLocked(lab, errLabUncertain)
	}

	revocation, err := preparedRevocationIntent(p)
	if err != nil {
		return l.faultMonitoredTunnelLocked(lab, errLabUncertain)
	}

	// Its own release is waiting: no new window, and no fault.
	if l.proxyReleases.waiting(revocation) {
		return errLabBusy
	}

	now := time.Now()

	if !p.monitor.fresh(now) {
		return l.faultMonitoredTunnelLocked(lab, errEvidenceUnavailable)
	}

	// The monitor goes first.
	if p.monitor.due(now) {
		return errLabBusy
	}

	backend, ok := l.generationProbes.(trafficWindowBackend)
	if !ok {
		return errLabUnavailable
	}

	generation, err := l.currentGenerationLocked(lab)
	if err != nil || generation != p.info.TunnelGeneration || state.candidateGenerationContradicted {
		return l.faultMonitoredTunnelLocked(lab, errLabUncertain)
	}

	// A window may delay the routine check, never the renewal: the gate stays closed only while the
	// monitor probes.
	healthUntil := p.monitor.renewBy()

	if healthUntil.Sub(now) <= trafficWindowMinHealth {
		return errLabBusy
	}

	err = backend.WithTrafficWindow(ctx, lab.Namespace, p.info.TunnelGeneration, p.info.IPv4, uid, healthUntil, run)

	// Refused before anything was opened: the monitor goes first, the tunnel stays.
	if errors.Is(err, ErrTrafficWindowTooLate) {
		return errLabBusy
	}

	if err != nil {
		return l.faultMonitoredTunnelLocked(lab, err)
	}

	return nil
}
