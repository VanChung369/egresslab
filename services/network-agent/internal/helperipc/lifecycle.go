package helperipc

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	OpVerifyLab = "VerifyLab"
	OpDeleteLab = "DeleteLab"

	LabSealed  = "sealed"
	LabFaulted = "faulted"
	LabDeleted = "deleted"

	maxManagedLabs = 8

	// A tunnel connect may need its whole operation time plus its own 40 s rollback, so the
	// response deadline exceeds lifecycleTimeout + tunnelCleanupTimeout.
	lifecycleTimeout         = 80 * time.Second
	lifecycleCleanupTimeout  = 12 * time.Second
	tunnelCleanupTimeout     = 40 * time.Second
	lifecycleResponseTimeout = 125 * time.Second
)

var (
	errLabAuthorization = errors.New("lab authorization denied")
	errLabBusy          = errors.New("another lab operation is in progress")
	errLabNotFound      = errors.New("no lab for this profile")
	errLabOwnership     = errors.New("lab ownership mismatch")
	errLabExists        = errors.New("profile already owns a lab")
	errLabLimit         = errors.New("lab limit reached")
	errLabInvalid       = errors.New("invalid lab request")
	errLabUnavailable   = errors.New("lab lifecycle unavailable")
	errLabUncertain     = errors.New("kernel state uncertain")
	errLabFaulted       = errors.New("lab is faulted")
)

// Order matters: a failed rollback joins the seal error with an uncertain state, which wins.
func labCode(err error) string {
	switch {
	case errors.Is(err, errLabUncertain):
		return CodeStateUncertain
	case errors.Is(err, errLabAuthorization):
		return CodeAuthorizationDenied
	case errors.Is(err, errLabBusy):
		return CodeLabBusy
	case errors.Is(err, errLabNotFound):
		return CodeLabNotFound
	case errors.Is(err, errLabOwnership):
		return CodeOwnershipMismatch
	case errors.Is(err, errLabExists):
		return CodeLabExists
	case errors.Is(err, errLabLimit):
		return CodeLabLimit
	case errors.Is(err, errLabInvalid):
		return CodeInvalidRequest
	case errors.Is(err, ErrStageNotFound):
		return CodeStageNotFound
	case errors.Is(err, ErrConfigRefused):
		return CodeConfigInvalid
	case errors.Is(err, ErrUnderlayUnavailable):
		return CodeUnderlayUnavailable
	case errors.Is(err, errEvidenceUnavailable):
		return CodeEvidenceUnavailable
	case errors.Is(err, errLabUnavailable):
		return CodeRuntimeUnavailable
	case errors.Is(err, ErrLabKernelIncompatible):
		return CodeKernelIncompatible
	case errors.Is(err, ErrLabRecoveryRequired):
		return CodeRecoveryRequired
	case errors.Is(err, ErrLabFirewallDrift):
		return CodeFirewallDrift
	case errors.Is(err, errLabFaulted), errors.Is(err, ErrLabTopology):
		return CodeLabFaulted
	default:
		return CodeInternal
	}
}

var labMessages = map[string]string{
	CodeAuthorizationDenied: "authorization denied",
	CodeLabBusy:             "another lab operation is in progress, or every managed tunnel slot is held",
	CodeLabNotFound:         "no lab for this profile",
	CodeStageNotFound:       "WireGuard stage not found; read stage-info and sign again",
	CodeUnderlayUnavailable: "VPN endpoint or the route to it unavailable; nothing was changed, try again",
	CodeEvidenceUnavailable: "no matching fresh verified egress evidence",
	CodeConfigInvalid:       "WireGuard config refused: not one the managed tunnel can use",
	CodeOwnershipMismatch:   "lab ownership mismatch",
	CodeLabExists:           "profile already owns a lab",
	CodeLabLimit:            "lab limit reached",
	CodeInvalidRequest:      "invalid lab request",
	CodeRuntimeUnavailable:  "lab lifecycle unavailable",
	CodeKernelIncompatible:  "kernel adds devices to new namespaces; see the helper log",
	CodeRecoveryRequired:    "leftover lab resources; run egresslab-lab-recover",
	CodeStateUncertain:      "kernel state uncertain; check recovery before restarting the helper, which loses egress retirement records",
	CodeFirewallDrift:       "lab firewall drifted; delete the lab",
	CodeLabFaulted:          "lab is faulted; delete the lab",
	CodeInternal:            "lab operation failed",
}

type LabBackend interface {
	// Preflight runs before a capability is consumed. Implementations wrap
	// ErrLabRecoveryRequired or ErrLabKernelIncompatible.
	Preflight(context.Context) error
	// Create can return ErrLabCreationRolledBack once the namespace and its ownership are settled.
	Create(context.Context) (string, error)
	Seal(context.Context, string) error
	Verify(context.Context, string) error
	Delete(context.Context, string) error
}

// LabInfo state "sealed" means namespace plus verified firewall only: no tunnel, no egress.
// "tunnel_configured" adds a configured WireGuard link, with no handshake or egress checked.
type LabInfo struct {
	ProfileID string `json:"profile_id"`
	Namespace string `json:"namespace"`
	State     string `json:"state"`
	Topology  string `json:"topology,omitempty"`
}

func validLabTopology(topology string) bool {
	return topology == "" || topology == LabDoubleHop
}

// LabLifecycle keeps ownership in memory only; after a crash the labs are orphans for
// egresslab-lab-recover.
type LabLifecycle struct {
	// Shared: independent operations of different profiles, each with its profile's guard (or none,
	// for helper-wide metadata). Exclusive: everything else, shutdown and containment included.
	mu sync.RWMutex

	profileOps profileOperationLocks // taken before mu, never while holding it

	// A waiting topology operation; the only queue there is. Taken after a guard, before mu.
	topology topologyAdmission

	backend LabBackend
	labs    labRegistry

	safety lifecycleSafety

	tunnels                 TunnelBackend                // nil unless the managed tunnel is enabled
	probes                  ProbeTunnelBackend           // nil unless the single-source probe is enabled
	multiProbes             MultiProbeTunnelBackend      // nil unless the multi-source probe is enabled
	generationProbes        GenerationProbeTunnelBackend // nil unless the generation-bound (V2) probe is enabled
	routeProbes             RouteProbeTunnelBackend      // explicitly configured for combined route probes
	routeMonitor            RouteMonitorTunnelBackend    // explicitly configured for route monitoring
	routeApplicationTraffic bool                         // immutable startup provisioning

	tunnelStates profileTunnelRegistry

	// Shared by every profile; only candidate_retirement_store.go touches the map.
	retirementMu         sync.RWMutex
	candidateRetirements map[string]*candidateRetirementRecord // by candidate reservation nonce

	logf func(format string, args ...any) // nil: logDetached

	clockStable func(from, to time.Time) bool // nil: evidenceClockStable; tests stand in for a step

	// Helper-wide even with several tunnels: each stream holds one of the server's general slots.
	proxySlots    proxyStreamCapacity
	proxyReleases proxyReleaseBarriers
	proxyKeepers  sync.WaitGroup
}

// labRegistry changes under l.mu, exclusive or shared with the profile's guard (a shared operation
// only faults a lab). settled marks an exclusive holder of l.mu that only faults labs (the monitor):
// ListLabs answers during those, and stays busy during any other exclusive operation.
type labRegistry struct {
	mu      sync.RWMutex
	labs    map[string]LabInfo
	closed  bool
	settled bool
	probing map[string]struct{} // profiles whose lab shows faulted only while a probe runs
}

func (r *labRegistry) get(profileID string) (LabInfo, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	lab, ok := r.labs[profileID]

	return lab, ok
}

func (r *labRegistry) set(profileID string, lab LabInfo) {
	r.mu.Lock()
	r.labs[profileID] = lab
	r.mu.Unlock()
}

func (r *labRegistry) remove(profileID string) {
	r.mu.Lock()
	delete(r.labs, profileID)
	r.mu.Unlock()
}

func (r *labRegistry) count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return len(r.labs)
}

// list is sorted by profile ID.
func (r *labRegistry) list() []LabInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.listLocked()
}

func (r *labRegistry) listLocked() []LabInfo {
	items := make([]LabInfo, 0, len(r.labs))
	for _, lab := range r.labs {
		items = append(items, lab)
	}

	sort.Slice(items, func(i, j int) bool { return items[i].ProfileID < items[j].ProfileID })

	return items
}

func (r *labRegistry) close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
}

// settle is set and cleared by the holder of l.mu, before it unlocks.
func (r *labRegistry) settle(on bool) {
	r.mu.Lock()
	r.settled = on
	r.mu.Unlock()
}

func (r *labRegistry) snapshot(onlySettled bool) ([]LabInfo, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if r.closed {
		return nil, errLabUnavailable
	}

	// A probe's transient state is never published.
	if len(r.probing) != 0 {
		return nil, errLabBusy
	}

	if onlySettled && !r.settled {
		return nil, errLabBusy
	}

	return r.listLocked(), nil
}

func (l *LabLifecycle) snapshot() ([]LabInfo, error) {
	if l == nil || l.safety.isClosed() {
		return nil, errLabUnavailable
	}

	// No lab is reported healthy while a containment waits for its finalization.
	if l.safety.hasPendingContainment() {
		l.tryFinalizeOwnershipContainment()

		if l.safety.hasPendingContainment() {
			return nil, errLabBusy
		}
	}

	// Shared operations publish only settled lab states.
	if l.topology.tryReader(&l.mu) {
		defer l.unlockSharedCoordinator()

		return l.snapshotWithSafety(false)
	}

	// The exclusive holder may be the monitor, which publishes settled states.
	return l.snapshotWithSafety(true)
}

// snapshotWithSafety reads the labs under safety.mu, so a containment that began after snapshot's
// first check is still seen. Lock order: safety, then the lab registry.
func (l *LabLifecycle) snapshotWithSafety(onlySettled bool) ([]LabInfo, error) {
	l.safety.mu.RLock()
	defer l.safety.mu.RUnlock()

	if l.safety.closed {
		return nil, errLabUnavailable
	}

	if l.safety.containmentPending {
		return nil, errLabBusy
	}

	return l.labs.snapshot(onlySettled)
}

func NewLabLifecycle(backend LabBackend) *LabLifecycle {
	return &LabLifecycle{backend: backend, labs: labRegistry{labs: make(map[string]LabInfo)}}
}

func isLifecycleOp(op string) bool {
	switch op {
	case helperauth.OpCreateLab, OpVerifyLab, OpDeleteLab, helperauth.OpConnectTunnel, helperauth.OpConnectRoute, OpDisconnect:
		return true
	default:
		return false
	}
}

func validLifecycleIntent(op string, in *helperauth.Intent) bool {
	if in == nil ||
		in.Operation != op ||
		!helperauth.ValidProfileID(in.ProfileID) ||
		in.ProbeIPv4 != "" ||
		in.TunnelGeneration != "" ||
		in.EvidenceNonce != "" ||
		in.ConfigSHA256 != "" ||
		in.HasLeaseFields() {
		return false
	}

	if op == helperauth.OpConnectRoute {
		return helperauth.ValidRouteConnectIntent(*in)
	}
	if in.HasRouteStageFields() {
		return false
	}

	switch op {
	case helperauth.OpCreateLab:
		return in.Namespace == "" && in.StageID == ""
	case helperauth.OpConnectTunnel:
		return helperauth.ValidLabNamespace(in.Namespace) && helperauth.ValidStageID(in.StageID)
	case OpVerifyLab, OpDeleteLab, OpDisconnect:
		return helperauth.ValidLabNamespace(in.Namespace) && in.StageID == ""
	default:
		return false
	}
}

func (l *LabLifecycle) execute(ctx context.Context, req Request, v *helperauth.Verifier) (LabInfo, error) {
	return l.executeWithAdmission(ctx, ctx, req, v)
}

// executeWithAdmission: admissionCtx ends only the wait for the lock (the server's shutdown); ctx is
// the operation's, which the wait spends.
func (l *LabLifecycle) executeWithAdmission(
	admissionCtx context.Context,
	ctx context.Context,
	req Request,
	v *helperauth.Verifier,
) (LabInfo, error) {
	if l == nil ||
		l.backend == nil ||
		req.Version != Version ||
		!validLifecycleIntent(req.Operation, req.Intent) {
		return LabInfo{}, errLabInvalid
	}

	mode := profileOperationExclusive
	if req.Operation == OpVerifyLab {
		mode = profileOperationVerify
	}

	var releaseOperation func()

	// One tunnel slot: refuse at once. With several, a bounded wait for shared operations to drain;
	// the capability is consumed only after it.
	if mode == profileOperationExclusive && l.tunnelStates.slotLimit() > 1 {
		release, err := l.lockTopologyOperation(admissionCtx, ctx, req, v)
		if err != nil {
			return LabInfo{}, err
		}

		releaseOperation = release
	} else {
		release, acquired := l.tryLockProfileOperationMode(req.Intent.ProfileID, mode)
		if !acquired {
			return LabInfo{}, errLabBusy
		}

		releaseOperation = release
	}
	defer releaseOperation()

	if l.safety.isClosed() || ctx.Err() != nil || admissionCtx.Err() != nil {
		return LabInfo{}, errLabUnavailable
	}

	if l.safety.hasLostOwnership() {
		return LabInfo{}, errLabUncertain
	}

	// Admitted, but nothing changed yet: another profile's due monitor check goes first.
	if mode == profileOperationExclusive && l.tunnelStates.slotLimit() > 1 {
		if err := l.checkTopologyHealthLocked(req.Intent.ProfileID, time.Now()); err != nil {
			return LabInfo{}, err
		}
	}

	intent := *req.Intent

	if req.Operation == helperauth.OpCreateLab {
		// No lab while every tunnel slot is taken; the managed preflight verifies the tunnels there are.
		if err := l.tunnelStates.canCreateLabLocked(); err != nil {
			return LabInfo{}, err
		}

		return l.createLocked(ctx, intent, req.Capability, v)
	}

	if req.Operation != helperauth.OpConnectTunnel && req.Operation != helperauth.OpConnectRoute && req.Capability != nil {
		return LabInfo{}, errLabAuthorization
	}

	lab, exists := l.labs.get(intent.ProfileID)
	if !exists {
		return LabInfo{}, errLabNotFound
	}

	if lab.Namespace != intent.Namespace {
		return LabInfo{}, errLabOwnership
	}

	switch req.Operation {
	case helperauth.OpConnectTunnel, helperauth.OpConnectRoute:
		return l.connectTunnelLocked(ctx, lab, intent, req.Capability, v)

	case OpVerifyLab:
		return l.verifyLocked(ctx, lab)

	case OpDisconnect:
		if l.tunnels == nil {
			return LabInfo{}, errLabUnavailable
		}

		return l.disconnectTunnelLocked(ctx, lab)

	case OpDeleteLab:
		return l.deleteLocked(ctx, lab)

	default:
		return LabInfo{}, errLabInvalid
	}
}

func (l *LabLifecycle) createLocked(
	ctx context.Context,
	intent helperauth.Intent,
	capability *helperauth.SignedCapability,
	v *helperauth.Verifier,
) (LabInfo, error) {
	if v == nil || capability == nil {
		return LabInfo{}, errLabAuthorization
	}

	if l.safety.creationBlocked() {
		return LabInfo{}, errLabUncertain
	}

	if l.labs.count()+l.tunnelStates.doubleHopCountLocked() >= maxManagedLabs {
		return LabInfo{}, errLabLimit
	}

	if _, exists := l.labs.get(intent.ProfileID); exists {
		return LabInfo{}, errLabExists
	}

	// Anything the preflight cannot prove clean blocks creation.
	if err := l.backend.Preflight(ctx); err != nil {
		if !errors.Is(err, ErrLabKernelIncompatible) && !errors.Is(err, ErrLabRecoveryRequired) {
			err = fmt.Errorf("%w: %w", ErrLabRecoveryRequired, err)
		}

		return LabInfo{}, err
	}

	if err := v.VerifyAndConsume(*capability, intent); err != nil {
		return LabInfo{}, fmt.Errorf("%w: %w", errLabAuthorization, err)
	}

	name, err := l.backend.Create(ctx)
	if err != nil {
		if errors.Is(err, ErrLabCreationRolledBack) {
			return LabInfo{}, err
		}
		l.blockNewAuthorizationLocked()
		return LabInfo{}, fmt.Errorf("%w: create namespace: %w", errLabUncertain, err)
	}

	if !helperauth.ValidLabNamespace(name) {
		l.blockNewAuthorizationLocked()
		return LabInfo{}, fmt.Errorf("%w: backend returned an invalid namespace", errLabUncertain)
	}

	// Another profile's namespace: never removed here, since it may be that profile's.
	for _, existing := range l.labs.list() {
		if existing.Namespace == name {
			return LabInfo{}, l.requestOwnershipContainmentLocked()
		}
	}

	lab := LabInfo{ProfileID: intent.ProfileID, Namespace: name, State: LabFaulted}

	// Tracked before sealing, so a failed rollback is not forgotten.
	l.labs.set(lab.ProfileID, lab)

	if err := l.backend.Seal(ctx, name); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), lifecycleCleanupTimeout)
		cleanupErr := l.backend.Delete(cleanupCtx, name)
		cancel()

		if cleanupErr == nil {
			l.labs.remove(lab.ProfileID)
			return LabInfo{}, fmt.Errorf("seal namespace %s (rolled back): %w", name, err)
		}

		l.blockNewAuthorizationLocked()

		return LabInfo{}, errors.Join(fmt.Errorf("%w: seal namespace %s: %w", errLabUncertain, name, err), cleanupErr)
	}

	lab.State = LabSealed
	l.labs.set(lab.ProfileID, lab)

	return lab, nil
}

// A faulted lab is never restored; only DeleteLab clears it.
func (l *LabLifecycle) verifyLocked(ctx context.Context, lab LabInfo) (LabInfo, error) {
	if lab.State == LabTunnelConfigured {
		return l.verifyTunnelLocked(ctx, lab)
	}

	if lab.State != LabSealed {
		return LabInfo{}, errLabFaulted
	}

	if err := l.safety.verificationError(lab.ProfileID); err != nil {
		return LabInfo{}, err
	}

	err := l.backend.Verify(ctx, lab.Namespace)

	if safetyErr := l.safety.verificationError(lab.ProfileID); safetyErr != nil {
		return LabInfo{}, safetyErr
	}

	if err != nil {
		lab.State = LabFaulted
		l.labs.set(lab.ProfileID, lab)

		return LabInfo{}, fmt.Errorf("%w: %w", errLabFaulted, err)
	}

	return lab, nil
}

// The tunnel goes first: a namespace is deleted only once the tunnel backend has released it.
func (l *LabLifecycle) deleteLocked(ctx context.Context, lab LabInfo) (LabInfo, error) {
	if err := l.clearTunnelLocked(ctx, lab); err != nil {
		return LabInfo{}, err
	}
	lab.Topology = ""

	if err := l.backend.Delete(ctx, lab.Namespace); err != nil {
		lab.State = LabFaulted
		l.labs.set(lab.ProfileID, lab)

		return LabInfo{}, fmt.Errorf("%w: %w", errLabFaulted, err)
	}

	l.labs.remove(lab.ProfileID)
	lab.State = LabDeleted

	return lab, nil
}

// Close must run after the server has stopped. It deletes each lab the same way DeleteLab does,
// tunnel first; labs that cannot be deleted stay for recovery. It can be called again.
func (l *LabLifecycle) Close() error {
	if l == nil {
		return nil
	}

	// Before waiting for the lock: from here, nothing new is authorized.
	l.safety.beginShutdown()
	defer l.proxyKeepers.Wait()

	l.mu.Lock()
	// An ownership failure in the cleanup below is finalized before the lock is let go.
	defer l.unlockExclusiveCoordinator()

	l.finalizeOwnershipContainmentLocked()

	l.labs.close()
	l.invalidateAllAuthorizationLocked()

	if l.safety.hasLostOwnership() {
		return fmt.Errorf("%w: helper ownership lost; resources kept for recovery", errLabUncertain)
	}

	var errs []error

	for _, lab := range l.labs.list() {
		ctx, cancel := context.WithTimeout(context.Background(), lifecycleTimeout)
		_, err := l.deleteLocked(ctx, lab)
		cancel()

		if err != nil {
			errs = append(errs, fmt.Errorf("cleanup %s: %w", lab.Namespace, err))
		}
	}

	return errors.Join(errs...)
}

// For shutdown and inconsistent ownership. The caller holds l.mu.
func (l *LabLifecycle) invalidateAllAuthorizationLocked() {
	for _, state := range l.tunnelStates.knownStatesLocked() {
		state.invalidateAuthorizationLocked()
	}
}

// A registry that cannot be trusted cannot say which profile is safe to clean up, so the whole
// helper is quarantined until a restart. The caller holds l.mu, exclusive or shared with the
// profile's guard; the last holder finalizes.
func (l *LabLifecycle) failTunnelOwnershipLocked(_ LabInfo) error {
	return l.requestOwnershipContainmentLocked()
}

func validLabResponse(req Request, resp Response) bool {
	if !isLifecycleOp(req.Operation) || !resp.OK {
		return resp.Lab == nil
	}

	if resp.Lab == nil ||
		req.Intent == nil ||
		resp.Lab.ProfileID != req.Intent.ProfileID ||
		!helperauth.ValidLabNamespace(resp.Lab.Namespace) ||
		!validLabTopology(resp.Lab.Topology) ||
		((resp.Lab.State == LabSealed || resp.Lab.State == LabDeleted) && resp.Lab.Topology != "") {
		return false
	}

	if req.Operation != helperauth.OpCreateLab && resp.Lab.Namespace != req.Intent.Namespace {
		return false
	}

	switch req.Operation {
	case OpDeleteLab:
		return resp.Lab.State == LabDeleted
	case helperauth.OpConnectTunnel:
		return resp.Lab.State == LabTunnelConfigured && resp.Lab.Topology == ""
	case helperauth.OpConnectRoute:
		return resp.Lab.State == LabTunnelConfigured && resp.Lab.Topology == LabDoubleHop
	case OpVerifyLab:
		return resp.Lab.State == LabSealed || resp.Lab.State == LabTunnelConfigured
	case OpDisconnect:
		return resp.Lab.State == LabSealed || resp.Lab.State == LabFaulted
	default:
		return resp.Lab.State == LabSealed
	}
}
