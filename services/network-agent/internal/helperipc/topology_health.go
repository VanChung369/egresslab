package helperipc

import (
	"fmt"
	"time"
)

// An admission margin, not an extension of the lease or a guaranteed budget for the operation.
const topologyMonitorMargin = 5 * time.Second

// errForeignMonitorDue is LAB_BUSY until another profile's monitor check has renewed its health.
var errForeignMonitorDue = fmt.Errorf("%w: another profile's monitor check must run first", errLabBusy)

// checkTopologyHealthLocked refuses a topology operation that would hold the lock while another
// profile's prepared lease needs its monitor check: health no longer fresh, a check due, or less than
// a check's budget and the margin left. The caller holds the exclusive l.mu and has changed nothing.
func (l *LabLifecycle) checkTopologyHealthLocked(profileID string, now time.Time) error {
	states, err := l.tunnelStates.validatedStatesLocked()
	if err != nil {
		return l.requestOwnershipContainmentLocked()
	}

	// Under a helper-wide block no authorized traffic is left to protect, and teardown must stay
	// possible.
	if l.safety.creationBlocked() {
		return nil
	}

	for _, state := range states {
		if state.tunnelProfile == profileID {
			continue
		}

		p := state.preparedLease
		if p == nil {
			continue
		}

		if !p.monitor.fresh(now) || l.monitorDueLocked(state, p, now) ||
			p.monitor.expiresAt.Sub(now) < egressMonitorBudget+topologyMonitorMargin {
			return errForeignMonitorDue
		}
	}

	return nil
}
