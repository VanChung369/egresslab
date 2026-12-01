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

// ErrTrafficWindowBusy: the backend's namespace or topology was busy; nothing was opened.
var ErrTrafficWindowBusy = errors.New("backend traffic window is busy")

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

// resolveTrafficWindowState finds the attempt for the exported entry point that names only a
// reservation, by membership alone: the helper holds one tunnel at most, and the window checks the
// reservation again under that profile's guard. Several tunnels will need a reservation index.
func (l *LabLifecycle) resolveTrafficWindowState(reservationID string) (*profileTunnelState, error) {
	if reservationID == "" {
		return nil, errLabAuthorization
	}

	if !l.mu.TryRLock() {
		return nil, errLabBusy
	}
	defer l.unlockSharedCoordinator()

	if l.safety.isClosed() {
		return nil, errLabAuthorization
	}

	if l.safety.hasLostOwnership() {
		return nil, errLabUncertain
	}

	states, err := l.tunnelStates.validatedStatesLocked()
	if err != nil {
		return nil, l.requestOwnershipContainmentLocked()
	}

	if len(states) != 1 {
		return nil, errLabAuthorization
	}

	return states[0], nil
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

	if l.safety.isClosed() {
		return errLabAuthorization
	}

	var profileID string

	if expectedState == nil {
		selected, err := l.resolveTrafficWindowState(reservationID)
		if err != nil {
			return err
		}

		expectedState, profileID = selected, selected.tunnelProfile
	} else {
		if expectedPlane == nil {
			return errLabInvalid
		}

		profileID = expectedPlane.profileID
	}

	// Shared: windows of different profiles overlap. Only this profile's state is written.
	release, acquired := l.tryLockProfileOperationMode(profileID, profileOperationDataPlane)
	if !acquired {
		return errLabBusy
	}
	defer release()

	if l.safety.isClosed() || ctx.Err() != nil {
		return errLabAuthorization
	}

	if l.safety.hasLostOwnership() {
		return errLabUncertain
	}

	if err := l.tunnelStates.validateLocked(); err != nil {
		return l.requestOwnershipContainmentLocked()
	}

	// Only the attempt resolved or held before the locks; a replacement is refused, never used.
	state, exists := l.tunnelStates.getLocked(profileID)
	if !exists || state == nil || state != expectedState || state.tunnelProfile != profileID {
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

	// A shutdown or containment cancels the window's context; one that came first refuses it here.
	trafficCtx, endWindow, err := l.safety.registerTrafficWindow(ctx)
	if err != nil {
		return err
	}
	defer endWindow()

	guardedRun := func(windowCtx context.Context) error {
		if !l.safety.allowsAuthorization() || windowCtx.Err() != nil {
			return errLabAuthorization
		}

		return run(windowCtx)
	}

	err = backend.WithTrafficWindow(trafficCtx, lab.Namespace, p.info.TunnelGeneration, p.info.IPv4, uid, healthUntil,
		guardedRun)

	// The backend has closed its gate, or tried to. Under quarantine no tunnel cleanup starts.
	if l.safety.hasLostOwnership() {
		return errors.Join(errLabUncertain, err)
	}

	if l.safety.isClosed() {
		return errors.Join(errLabUnavailable, err)
	}

	// Refused before anything was opened: the monitor goes first, the tunnel stays.
	if errors.Is(err, ErrTrafficWindowTooLate) || errors.Is(err, ErrTrafficWindowBusy) {
		return errLabBusy
	}

	if err != nil {
		return l.faultMonitoredTunnelLocked(lab, err)
	}

	return nil
}
