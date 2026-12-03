package helperipc

import (
	"context"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// OpLeaseInfo reads whether a lab's tunnel holds a prepared lease, and for which reservation.
const OpLeaseInfo = "LeaseInfo"

// LeaseInfo is one snapshot of the helper's state, without nonces or absolute times: the guest's
// clock is not the controller's. Healthy is the monitor's health, fresh by the helper's clock when
// read. It authorizes nothing.
type LeaseInfo struct {
	ProfileID     string `json:"profile_id"`
	Namespace     string `json:"namespace"`
	Prepared      bool   `json:"prepared"`
	AuthorityID   string `json:"authority_id"`
	ReservationID string `json:"reservation_id"`
	Healthy       bool   `json:"healthy"`
}

func (p *LeaseInfo) valid() bool {
	if p == nil || !helperauth.ValidProfileID(p.ProfileID) || !helperauth.ValidLabNamespace(p.Namespace) {
		return false
	}

	if !p.Prepared {
		return p.AuthorityID == "" && p.ReservationID == "" && !p.Healthy
	}

	return helperauth.ValidAuthorityID(p.AuthorityID) && helperauth.ValidReservationID(p.ReservationID)
}

// validLeaseInfoIntent: a read-only request names the lab, and nothing else.
func validLeaseInfoIntent(intent *helperauth.Intent) bool {
	return intent != nil &&
		helperauth.ValidProfileID(intent.ProfileID) &&
		helperauth.ValidLabNamespace(intent.Namespace) &&
		*intent == helperauth.Intent{Operation: OpLeaseInfo, ProfileID: intent.ProfileID, Namespace: intent.Namespace}
}

func validLeaseInfoResponse(req Request, resp Response) bool {
	if req.Operation != OpLeaseInfo || !resp.OK {
		return resp.Lease == nil
	}

	return req.Capability == nil &&
		validLeaseInfoIntent(req.Intent) &&
		resp.Lease.valid() &&
		resp.Lease.ProfileID == req.Intent.ProfileID &&
		resp.Lease.Namespace == req.Intent.Namespace
}

// readLeaseInfo reads the lab and its tunnel's prepared lease, without verifying the kernel or
// changing anything: a mismatch is reported, never acted on. Like a new stream, it waits for the
// profile's guard until ctx ends: a running plane lets it go between traffic windows.
func (l *LabLifecycle) readLeaseInfo(ctx context.Context, intent *helperauth.Intent) (LeaseInfo, error) {
	if !validLeaseInfoIntent(intent) {
		return LeaseInfo{}, errLabInvalid
	}

	if l == nil || ctx.Err() != nil {
		return LeaseInfo{}, errLabUnavailable
	}

	var releaseOperation func()

	for {
		release, acquired := l.tryLockProfileOperationMode(intent.ProfileID, profileOperationMetadata)
		if acquired {
			releaseOperation = release
			break
		}

		timer := time.NewTimer(20 * time.Millisecond)

		select {
		case <-ctx.Done():
			timer.Stop()
			return LeaseInfo{}, errLabBusy
		case <-timer.C:
		}
	}
	defer releaseOperation()

	if l.safety.isClosed() {
		return LeaseInfo{}, errLabUnavailable
	}

	if l.safety.creationBlocked() {
		return LeaseInfo{}, errLabUncertain
	}

	lab, exists := l.labs.get(intent.ProfileID)
	if !exists {
		return LeaseInfo{}, errLabNotFound
	}

	if lab.Namespace != intent.Namespace {
		return LeaseInfo{}, errLabOwnership
	}

	result := LeaseInfo{ProfileID: lab.ProfileID, Namespace: lab.Namespace}

	switch lab.State {
	case LabTunnelConfigured:
	case LabSealed:
		return result, nil
	default:
		return LeaseInfo{}, errLabFaulted
	}

	state, exists := l.tunnelStates.getLocked(lab.ProfileID)
	if !exists || state == nil || state.namespace != lab.Namespace {
		return LeaseInfo{}, errLabUncertain
	}

	if p := state.preparedLease; p != nil {
		if p.info.ProfileID != lab.ProfileID || p.info.Namespace != lab.Namespace {
			return LeaseInfo{}, errLabUncertain
		}

		result.Prepared = true
		result.AuthorityID = p.info.AuthorityID
		result.ReservationID = p.info.ReservationID
		result.Healthy = p.monitor.fresh(time.Now())
	}

	if !result.valid() {
		return LeaseInfo{}, errLabUncertain
	}

	return result, nil
}

// ReadLeaseInfo reads a lab's prepared lease. It sends no capability.
func ReadLeaseInfo(ctx context.Context, socketPath, profileID, namespace string) (Response, error) {
	intent := helperauth.Intent{Operation: OpLeaseInfo, ProfileID: profileID, Namespace: namespace}

	if !validLeaseInfoIntent(&intent) {
		return Response{}, &Error{Code: CodeInvalidRequest, Message: "invalid lease request"}
	}

	return callRequest(ctx, socketPath, Request{Version: Version, Operation: OpLeaseInfo, Intent: &intent})
}
