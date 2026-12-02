package helperipc

import (
	"context"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// How long a topology operation waits for shared operations to drain; the wait spends the
// operation's own lifecycleTimeout. Variables for tests.
var (
	topologyBuildWait    = 20 * time.Second
	topologyTeardownWait = 35 * time.Second
	topologyRetryGap     = 20 * time.Millisecond

	// A build stops waiting while this much of its capability is left, for its preflight and the
	// consumption after admission.
	topologyCapabilityReserve = 10 * time.Second
)

// lockTopologyOperation takes the profile's guard and the exclusive l.mu for create, connect,
// disconnect or delete with several tunnel slots. Its ticket stops new shared operations, but other
// profiles' monitor checks, while the running ones finish; none is cancelled. admissionCtx ends the wait (the server's shutdown), ctx is
// the operation's. A capability is only checked here, and consumed later, after admission.
//
// A wait that ends without admission answers LAB_BUSY, never AUTHORIZATION_DENIED: the request did
// nothing, and the controller asks again with a new capability.
func (l *LabLifecycle) lockTopologyOperation(
	admissionCtx context.Context,
	ctx context.Context,
	req Request,
	v *helperauth.Verifier,
) (func(), error) {
	intent := *req.Intent
	teardown := req.Operation == OpDeleteLab || req.Operation == OpDisconnect

	if ctx.Err() != nil || admissionCtx.Err() != nil || l.safety.isClosed() {
		return nil, errLabUnavailable
	}

	if l.safety.hasLostOwnership() {
		return nil, errLabUncertain
	}

	wait := topologyBuildWait

	var useBy time.Time

	if teardown {
		wait = topologyTeardownWait

		if req.Capability != nil {
			return nil, errLabAuthorization
		}

		// Checked again under the lock.
		lab, exists := l.labs.get(intent.ProfileID)
		if !exists {
			return nil, errLabNotFound
		}

		if lab.Namespace != intent.Namespace {
			return nil, errLabOwnership
		}
	} else {
		if v == nil || req.Capability == nil || v.Check(*req.Capability, intent) != nil {
			return nil, errLabAuthorization
		}

		if l.safety.creationBlocked() {
			return nil, errLabUncertain
		}

		if err := l.precheckTopologyBuild(req.Operation, intent); err != nil {
			return nil, err
		}

		// Monotonic from here, so a wall-clock step does not move it.
		left := time.Until(time.Unix(req.Capability.Claims.NotAfter, 0))
		useBy = time.Now().Add(left - topologyCapabilityReserve)
	}

	waitCtx, cancel := context.WithTimeout(admissionCtx, wait)
	defer cancel()

	ticket, ok := l.topology.beginFor(teardown, intent.ProfileID)
	if !ok {
		return nil, errLabBusy
	}

	admitted := false

	defer func() {
		if !admitted {
			l.topology.end(ticket)
			l.tryFinalizeOwnershipContainment()
		}
	}()

	tick := time.NewTicker(topologyRetryGap)
	defer tick.Stop()

	for {
		if ctx.Err() != nil || admissionCtx.Err() != nil || l.safety.isClosed() {
			return nil, errLabUnavailable
		}

		if l.safety.hasLostOwnership() || (!teardown && l.safety.creationBlocked()) {
			return nil, errLabUncertain
		}

		if waitCtx.Err() != nil || !l.topology.owns(ticket) {
			return nil, errLabBusy
		}

		if guard, ok := l.profileOps.tryAcquire(intent.ProfileID); ok {
			if l.topology.tryAdmit(ticket, &l.mu) {
				admitted = true

				return func() {
					l.finalizeOwnershipContainmentLocked()

					l.mu.Unlock()
					guard.release()

					l.topology.end(ticket)
					l.tryFinalizeOwnershipContainment()
				}, nil
			}

			guard.release()
		}

		// Only a build that had to wait is refused for its capability's time.
		if !teardown && !time.Now().Before(useBy) {
			return nil, errLabBusy
		}

		select {
		case <-ctx.Done():
			return nil, errLabUnavailable
		case <-waitCtx.Done():
			if admissionCtx.Err() != nil {
				return nil, errLabUnavailable
			}

			return nil, errLabBusy
		case <-tick.C:
		}
	}
}

// precheckTopologyBuild refuses, before any wait, a build the lock would not let through anyway. Each
// check runs again under the lock. Not read here: a lab's faulted state, which a probe shows for a
// moment, and the lab count, which another profile's create may still roll back (LAB_LIMIT is
// terminal for the controller).
func (l *LabLifecycle) precheckTopologyBuild(op string, intent helperauth.Intent) error {
	if op == helperauth.OpCreateLab {
		if err := l.tunnelStates.canCreateLabLocked(); err != nil {
			return err
		}

		if _, exists := l.labs.get(intent.ProfileID); exists {
			return errLabExists
		}

		return nil
	}

	lab, exists := l.labs.get(intent.ProfileID)
	if !exists {
		return errLabNotFound
	}

	if lab.Namespace != intent.Namespace {
		return errLabOwnership
	}

	if lab.State == LabTunnelConfigured {
		return errTunnelSlotBusy
	}

	return l.tunnelStates.canClaimLabLocked(lab)
}
