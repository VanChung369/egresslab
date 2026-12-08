package desktop

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// labEngine signs and reserves nothing itself, and cleans up nothing after a failure.
type labEngine struct {
	dataDir    string
	profiles   profileStore
	deps       labops.Deps
	newRuntime func(kind string, opts labruntime.Options) (labruntime.RuntimeProvider, error)
	open       func(ctx context.Context, provider labruntime.RuntimeProvider) labOps
	endpoints  *endpointRegistry
	listen     func(ctx context.Context, endpointID string, step Step) (endpointListener, error)
	stopWait   time.Duration

	policies        *recoveryPolicies
	gate            *sync.Mutex
	tracker         func(kind OperationKind, profileID string) *trackedOperation
	recoveryTimings labops.RecoveryTimings
	drainWait       time.Duration

	// A connection check's timeout and HTTPS roots (nil: the embedded public roots).
	checkTimeout time.Duration
	checkRoots   *x509.CertPool
	ips          *ipHistory // nil: checks are not kept

	stepTimeout time.Duration // per labops call, as per CLI command
	readTimeout time.Duration

	// Retried where serve-endpoint's recovery retries them, and as often.
	probeAttempts int // EVIDENCE_UNAVAILABLE
	probeGap      time.Duration
	busyAttempts  int // RESERVATION_BUSY
	busyGap       time.Duration
	labBusyWait   time.Duration // LAB_BUSY
	labBusyGap    time.Duration
	leaseReadWait time.Duration // a snapshot's LAB_BUSY lease reads, per route

	healthWait time.Duration
	healthGap  time.Duration
}

func newLabEngine(dataDir string, deps labops.Deps, profiles profileStore) *labEngine {
	e := &labEngine{
		dataDir:       dataDir,
		profiles:      profiles,
		deps:          deps,
		newRuntime:    labruntime.New,
		stepTimeout:   300 * time.Second,
		readTimeout:   45 * time.Second,
		probeAttempts: 4,
		probeGap:      5 * time.Second,
		busyAttempts:  6,
		busyGap:       time.Second,
		labBusyWait:   labops.DefaultLeaseBusyWait, // as recovery: a foreign monitor check runs up to 30 s
		labBusyGap:    time.Second,
		leaseReadWait: 10 * time.Second,
		healthWait:    30 * time.Second, // the helper monitor's renewal budget
		healthGap:     2 * time.Second,
		endpoints:     newEndpointRegistry(),
		stopWait:      10 * time.Second,

		policies:        newRecoveryPolicies(dataDir),
		recoveryTimings: labops.DefaultRecoveryTimings(),
		drainWait:       10 * time.Second,
		checkTimeout:    30 * time.Second,
	}
	e.open = e.openSession
	e.listen = e.listenEndpoint

	return e
}

// labOps lets tests stand in for labops.Session.
type labOps interface {
	HelperInfo() (control.LabHelperInfo, error)
	TrustRuntime() (control.TrustedRuntime, error)
	CurrentRuntime(state *control.RuntimeState) (control.TrustedRuntime, control.LabHelperInfo, error)
	ListLabs() ([]control.LabInfo, error)
	StageInfo(profileID string) (control.LabStageInfo, error)
	StageConfig(profileID string, config []byte) (control.LabStageInfo, error)
	CreateLab(profileID string) (control.LabInfo, error)
	ConnectTunnel(profileID, namespace, stageID string) (control.LabInfo, error)
	ProbeEgressMulti(profileID, namespace string) (control.LabMultiProbeInfo, error)
	ListReservations() (labops.ReservationListResult, error)
	ReserveEgress(profileID, namespace string) (labops.ReserveResult, error)
	LeaseInfo(profileID, namespace string) (control.LabLeaseInfo, error)
	ReleaseEgress(reservationID string) (labops.ReleaseResult, error)
	DeleteLab(profileID, namespace string) (control.LabInfo, error)
	UnbindProfile(profileID string) (*control.RuntimeState, error)
	UntrustUnusedRuntime(runtimeID string) (*control.RuntimeState, error)
}

type sessionOps struct{ *labops.Session }

func (s sessionOps) HelperInfo() (control.LabHelperInfo, error) {
	return s.Provider.Transport().HelperInfo(s.Ctx)
}

// LeaseInfo authorizes nothing: it only reports what the helper holds for the lab.
func (s sessionOps) LeaseInfo(profileID, namespace string) (control.LabLeaseInfo, error) {
	return s.Provider.Transport().LeaseInfo(s.Ctx, profileID, namespace)
}

func (e *labEngine) openSession(ctx context.Context, provider labruntime.RuntimeProvider) labOps {
	return sessionOps{&labops.Session{Deps: e.deps, DataDir: e.dataDir, Provider: provider, Ctx: ctx}}
}

func (e *labEngine) within(ctx context.Context, provider labruntime.RuntimeProvider, timeout time.Duration,
	fn func(s labOps) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	return fn(e.open(ctx, provider))
}

func (e *labEngine) track(kind OperationKind, profileID string) *trackedOperation {
	if e.tracker == nil {
		return nil
	}

	return e.tracker(kind, profileID)
}

func (e *labEngine) runtimeFor(rt control.TrustedRuntime) (labruntime.RuntimeProvider, error) {
	provider, err := e.newRuntime(rt.Provider, labruntime.Options{WSLDistro: rt.Target, LimaInstance: rt.Target})
	if err != nil {
		return nil, labruntime.Errorf(labruntime.CodeRuntimeUnavailable, err.Error())
	}

	if provider.Kind() != rt.Provider || provider.Target() != rt.Target {
		return nil, labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "selected runtime does not match the trusted one")
	}

	return provider, nil
}

func trustedRuntime(state *control.RuntimeState, id string) (control.TrustedRuntime, bool) {
	for _, rt := range state.Runtimes {
		if rt.ID == id {
			return rt, true
		}
	}

	return control.TrustedRuntime{}, false
}

func (e *labEngine) Admit(r OperationRequest) (string, error) {
	switch r.Kind {
	case OpTrustRuntime:
		// labruntime refuses a name that is not a plain token, such as one read as an option.
		provider, err := e.newRuntime(r.Provider, labruntime.Options{WSLDistro: r.Target, LimaInstance: r.Target})
		if err != nil || provider.Kind() != r.Provider || provider.Target() != r.Target || (r.Provider == "wsl" && r.Target == "") {
			return "", errInvalidRequest
		}

		return "", nil

	case OpUntrust:
		state, err := control.LoadRuntimeState(e.dataDir)
		if err != nil {
			return "", err
		}

		if err := unusedRuntime(state, r.RuntimeID); err != nil {
			return "", err
		}

		return r.RuntimeID, nil

	case OpConnect, OpConnectMonitoredRoute:
		profile, err := labops.LoadProfile(e.dataDir, r.ProfileID)
		if err != nil {
			return "", labruntime.Errorf(CodeProfileNotFound, "profile not found")
		}

		if r.Kind == OpConnectMonitoredRoute {
			if err := labops.RequireMonitoredConnectProfile(profile); err != nil {
				return "", err
			}
		} else if err := labops.RequireSingleHop(profile); err != nil {
			return "", err
		}

		state, err := control.LoadRuntimeState(e.dataDir)
		if err != nil {
			return "", err
		}

		if _, ok := trustedRuntime(state, r.RuntimeID); !ok {
			return "", labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "runtime is not trusted")
		}
		if binding, bound := state.Binding(r.ProfileID); r.Kind == OpConnectMonitoredRoute && bound && binding.RuntimeID != r.RuntimeID {
			return "", labruntime.Errorf(labruntime.CodeOwnershipMismatch, "profile is bound to another runtime")
		}

		// A served profile keeps its route; one of its endpoints may be recovering it.
		if id, ok := e.endpoints.activeFor(r.ProfileID); ok {
			return "", labruntime.Errorf(CodeEndpointActive, fmt.Sprintf("endpoint %s is served; stop it first", id))
		}

		return r.RuntimeID, nil

	case OpReconnect, OpDisconnect, OpUnbind:
		state, err := control.LoadRuntimeState(e.dataDir)
		if err != nil {
			return "", err
		}

		binding, ok := state.Binding(r.ProfileID)
		if !ok {
			return "", labruntime.Errorf(CodeProfileNotBound, "profile has no runtime binding")
		}

		if id, ok := e.endpoints.activeFor(r.ProfileID); ok {
			return "", labruntime.Errorf(CodeEndpointActive, fmt.Sprintf("endpoint %s is served; stop it first", id))
		}

		if r.Kind == OpReconnect {
			profile, err := labops.LoadProfile(e.dataDir, r.ProfileID)
			if err != nil {
				return "", labruntime.Errorf(CodeProfileNotFound, "profile not found")
			}
			if err := labops.RequireSingleHop(profile); err != nil {
				return "", err
			}
		}

		return binding.RuntimeID, nil

	case OpStartProxy:
		return e.admitEndpoint(r.EndpointID)

	case OpDeleteProfile:
		return "", e.admitProfileDelete(r.ProfileID)

	case OpStartProfile:
		return e.admitProfileStart(r.ProfileID)

	case OpStopProfile:
		return "", nil

	case OpCheckConnection:
		_, err := e.endpoints.checkTarget(r.EndpointID)
		return "", err

	case OpRotateCredentials:
		endpoint, err := labops.LookupEndpoint(e.dataDir, r.EndpointID)
		if err != nil {
			return "", labruntime.Errorf(CodeEndpointNotFound, "endpoint not found")
		}
		if endpoint.NoAuthentication {
			return "", labruntime.Errorf(CodeCredentialsDisabled, "the endpoint does not use credentials")
		}

		if e.endpoints.active(r.EndpointID) {
			return "", labruntime.Errorf(CodeEndpointActive, "the endpoint is starting or served; stop it first")
		}

		return "", nil

	case OpImportConfig:
		profile, err := labops.LoadProfile(e.dataDir, r.ProfileID)
		if err != nil {
			return "", labruntime.Errorf(CodeProfileNotFound, "profile not found")
		}

		if err := requireImportTopology(profile, r.StageRole); err != nil {
			return "", err
		}

		state, err := control.LoadRuntimeState(e.dataDir)
		if err != nil {
			return "", err
		}

		if _, ok := trustedRuntime(state, r.RuntimeID); !ok {
			return "", labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "runtime is not trusted")
		}

		if binding, bound := state.Binding(r.ProfileID); bound && binding.RuntimeID != r.RuntimeID {
			return "", labruntime.Errorf(labruntime.CodeOwnershipMismatch, "profile is bound to another runtime")
		}

		if id, ok := e.endpoints.activeFor(r.ProfileID); ok {
			return "", labruntime.Errorf(CodeEndpointActive, fmt.Sprintf("endpoint %s is served; stop it first", id))
		}

		return r.RuntimeID, nil

	case OpStopProxy:
		if _, err := labops.LookupEndpoint(e.dataDir, r.EndpointID); err != nil && !e.endpoints.active(r.EndpointID) {
			return "", labruntime.Errorf(CodeEndpointNotFound, "endpoint not found")
		}

		return "", nil
	}

	return "", errInvalidRequest
}

func (e *labEngine) TrustRuntime(ctx context.Context, kind, target string, step Step) (string, error) {
	if err := step("read_helper", false); err != nil {
		return "", err
	}

	provider, err := e.newRuntime(kind, labruntime.Options{WSLDistro: target, LimaInstance: target})
	if err != nil || provider.Kind() != kind || provider.Target() != target {
		return "", errInvalidRequest
	}

	// Read first, so that an unreachable runtime is a plain failure rather than an uncertain trust.
	if err := e.within(ctx, provider, e.readTimeout, func(s labOps) error {
		_, err := s.HelperInfo()
		return err
	}); err != nil {
		return "", err
	}

	if err := step("trust_runtime", true); err != nil {
		return "", err
	}

	var rt control.TrustedRuntime

	err = e.within(ctx, provider, e.stepTimeout, func(s labOps) (err error) {
		rt, err = s.TrustRuntime()
		return err
	})

	return rt.ID, err
}

func unusedRuntime(state *control.RuntimeState, runtimeID string) error {
	if _, ok := trustedRuntime(state, runtimeID); !ok {
		return labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "runtime is not trusted")
	}

	for _, b := range state.Bindings {
		if b.RuntimeID == runtimeID {
			return labruntime.Errorf(labops.CodeRuntimeInUse, fmt.Sprintf("profile %s is bound to the runtime; unbind it first", b.ProfileID))
		}
	}

	return nil
}

// Untrust never calls the runtime, so one that is gone can be removed too.
func (e *labEngine) Untrust(ctx context.Context, runtimeID string, step Step) error {
	if err := step("check_runtime", false); err != nil {
		return err
	}

	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		return err
	}

	if err := unusedRuntime(state, runtimeID); err != nil {
		return err
	}

	// Only local files change, so a runtime this machine cannot start is untrusted too.
	if err := e.within(ctx, nil, e.readTimeout, func(s labOps) error {
		holds, err := s.ListReservations()
		if err != nil {
			return err
		}

		for _, hold := range holds.Reservations {
			if hold.Owner.RuntimeID == runtimeID {
				return labruntime.Errorf(CodeRuntimeHoldsAddress, "an address no bound profile owns is held on the runtime")
			}
		}

		return nil
	}); err != nil {
		return err
	}

	if err := step("untrust_runtime", true); err != nil {
		return err
	}

	return e.within(ctx, nil, e.stepTimeout, func(s labOps) error {
		_, err := s.UntrustUnusedRuntime(runtimeID)
		return err
	})
}

// ImportConfig's config never leaves memory on this side.
func (e *labEngine) ImportConfig(ctx context.Context, profileID, runtimeID string, config []byte, step Step) (string, error) {
	return e.importConfig(ctx, profileID, runtimeID, "", config, step)
}

func (e *labEngine) ImportRouteConfig(ctx context.Context, profileID, runtimeID, role string, config []byte, step Step) (string, error) {
	if !control.ValidRouteStageRole(role) {
		return "", errInvalidRequest
	}
	return e.importConfig(ctx, profileID, runtimeID, role, config, step)
}

func requireImportTopology(profile control.RoutingProfile, role string) error {
	if role == "" {
		return labops.RequireSingleHop(profile)
	}
	if !profile.DirectDoubleHop() {
		return labruntime.Errorf(labops.CodeRouteUnsupported, "hop configs require a direct double-hop profile")
	}
	return nil
}

type routeStageOps interface {
	StageRouteConfig(profileID, role string, config []byte) (control.LabStageInfo, error)
}

func (e *labEngine) importConfig(ctx context.Context, profileID, runtimeID, role string, config []byte, step Step) (string, error) {
	if err := step("validate", false); err != nil {
		return "", err
	}

	release, err := e.holdRecovery(profileID)
	if err != nil {
		return "", err
	}
	defer release()

	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		return "", err
	}

	rt, ok := trustedRuntime(state, runtimeID)
	if !ok {
		return "", labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "runtime is not trusted")
	}

	provider, err := e.runtimeFor(rt)
	if err != nil {
		return "", err
	}

	if err := e.within(ctx, provider, e.readTimeout, func(s labOps) error {
		profile, err := labops.LoadProfile(e.dataDir, profileID)
		if err != nil {
			return labruntime.Errorf(CodeProfileNotFound, "profile not found")
		}

		if err := requireImportTopology(profile, role); err != nil {
			return err
		}

		current, info, err := s.CurrentRuntime(state)
		if err != nil {
			return err
		}

		if current.ID != rt.ID {
			return labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "the selected runtime is not the trusted one")
		}

		if err := labops.RequireSigningRuntime(current, info); err != nil {
			return err
		}

		minimumInterface := control.LabStageConfigInterface
		if role != "" {
			minimumInterface = control.LabRouteInterface
			if _, ok := s.(routeStageOps); !ok {
				return labruntime.Errorf(labruntime.CodeOperationDisabled, "route import is unavailable")
			}
		}
		if info.Interface < minimumInterface {
			return labruntime.Errorf(CodeHelperIncompatible, "the runtime's helper predates WireGuard import; reinstall the runtime")
		}

		holds, err := s.ListReservations()
		if err != nil {
			return err
		}

		for _, hold := range holds.Reservations {
			if hold.Owner.ProfileID == profileID {
				return labruntime.Errorf(labops.CodeReservationHeld, "the profile holds an address; disconnect it first")
			}
		}

		return nil
	}); err != nil {
		return "", err
	}

	if err := step("stage_config", true); err != nil {
		return "", err
	}

	var stage control.LabStageInfo

	err = e.within(ctx, provider, e.readTimeout, func(s labOps) (err error) {
		if role == "" {
			stage, err = s.StageConfig(profileID, config)
		} else if route, ok := s.(routeStageOps); ok {
			stage, err = route.StageRouteConfig(profileID, role, config)
		} else {
			err = labruntime.Errorf(labruntime.CodeOperationDisabled, "route import is unavailable")
		}
		return err
	})

	return stage.StageID, err
}

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// whileLabBusy repeats a create, connect or delete while the helper refuses it with LAB_BUSY, which
// changes nothing. Another profile's due monitor check, after a clock step say, clears within
// labBusyWait; every tunnel slot taken does not, and is refused once labBusyWait ends.
func (e *labEngine) whileLabBusy(ctx context.Context, op func() error) error {
	deadline := time.Now().Add(e.labBusyWait)

	for {
		err := op()

		remaining := time.Until(deadline)
		if labruntime.ErrorCode(err) != labruntime.CodeLabBusy || remaining <= 0 {
			return err
		}

		if err := pause(ctx, min(e.labBusyGap, remaining)); err != nil {
			return err
		}
	}
}

// Connect does what create-lab, connect-tunnel, probe-egress-multi and reserve-egress do. A failure
// leaves whatever exists for the snapshot and for disconnect.
func (e *labEngine) Connect(ctx context.Context, profileID, runtimeID, stageID string, step Step) (string, error) {
	if err := step("validate", false); err != nil {
		return "", err
	}

	release, err := e.holdRecovery(profileID)
	if err != nil {
		return "", err
	}
	defer release()

	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		return "", err
	}

	rt, ok := trustedRuntime(state, runtimeID)
	if !ok {
		return "", labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "runtime is not trusted")
	}

	provider, err := e.runtimeFor(rt)
	if err != nil {
		return "", err
	}

	// Before anything is created: a hold for the profile would refuse the reserve after the lab and
	// tunnel exist.
	if err := e.within(ctx, provider, e.readTimeout, func(s labOps) error {
		profile, err := labops.LoadProfile(e.dataDir, profileID)
		if err != nil {
			return labruntime.Errorf(CodeProfileNotFound, "profile not found")
		}

		if err := labops.RequireSingleHop(profile); err != nil {
			return err
		}

		current, info, err := s.CurrentRuntime(state)
		if err != nil {
			return err
		}

		if current.ID != rt.ID {
			return labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "the selected runtime is not the trusted one")
		}

		if err := labops.RequireSigningRuntime(current, info); err != nil {
			return err
		}

		if err := requireHelperInterface(info); err != nil {
			return err
		}

		holds, err := s.ListReservations()
		if err != nil {
			return err
		}

		for _, hold := range holds.Reservations {
			if hold.Owner.ProfileID == profileID {
				return labruntime.Errorf(labops.CodeReservationHeld, "the profile already holds an address; disconnect it first")
			}
		}

		return nil
	}); err != nil {
		return "", err
	}

	if err := step("read_stage", false); err != nil {
		return "", err
	}

	var stage control.LabStageInfo

	if err := e.within(ctx, provider, e.readTimeout, func(s labOps) (err error) {
		stage, err = s.StageInfo(profileID)
		return err
	}); err != nil {
		return "", err
	}

	// The stage the user confirmed, when named, must still be the current one.
	if stageID != "" && stage.StageID != stageID {
		return "", labruntime.Errorf(labruntime.CodeStageNotFound, "the confirmed WireGuard stage is no longer current")
	}

	stageID = stage.StageID

	if !stage.Compatible {
		return stageID, labruntime.Errorf(labruntime.CodeInvalidRequest, "WireGuard stage is not compatible with the VPN runtime")
	}

	if err := step("create_lab", true); err != nil {
		return stageID, err
	}

	var lab control.LabInfo

	if err := e.whileLabBusy(ctx, func() error {
		return e.within(ctx, provider, e.stepTimeout, func(s labOps) (err error) {
			lab, err = s.CreateLab(profileID)
			return err
		})
	}); err != nil {
		return stageID, err
	}

	namespace := lab.Namespace

	if err := step("connect_tunnel", true); err != nil {
		return stageID, err
	}

	if err := e.whileLabBusy(ctx, func() error {
		return e.within(ctx, provider, e.stepTimeout, func(s labOps) error {
			_, err := s.ConnectTunnel(profileID, namespace, stageID)
			return err
		})
	}); err != nil {
		return stageID, err
	}

	if err := step("verify_egress", false); err != nil {
		return stageID, err
	}

	for i := 1; ; i++ {
		err := e.within(ctx, provider, e.stepTimeout, func(s labOps) error {
			_, err := s.ProbeEgressMulti(profileID, namespace)
			return err
		})
		if err == nil {
			break
		}

		if labruntime.ErrorCode(err) != labruntime.CodeEvidenceUnavailable || i >= e.probeAttempts {
			return stageID, err
		}

		if err := pause(ctx, e.probeGap); err != nil {
			return stageID, err
		}
	}

	if err := step("reserve_ip", true); err != nil {
		return stageID, err
	}

	var reserved labops.ReserveResult

	for i := 1; ; i++ {
		err := e.within(ctx, provider, e.stepTimeout, func(s labOps) (err error) {
			reserved, err = s.ReserveEgress(profileID, namespace)
			return err
		})
		if err == nil {
			break
		}

		if labruntime.ErrorCode(err) != labops.CodeReservationBusy || i >= e.busyAttempts {
			return stageID, err
		}

		if err := pause(ctx, e.busyGap); err != nil {
			return stageID, err
		}
	}

	if err := step("confirm_lease", false); err != nil {
		return stageID, err
	}

	lease, err := e.preparedLease(ctx, provider, profileID, namespace, reserved)
	if err != nil {
		return stageID, err
	}

	if err := step("confirm_health", false); err != nil {
		return stageID, err
	}

	deadline := time.Now().Add(e.healthWait)

	for !lease.Healthy {
		if !time.Now().Before(deadline) {
			return stageID, labruntime.Errorf(CodeMonitorUnhealthy, "the helper's egress monitor reports no fresh health")
		}

		if err := pause(ctx, e.healthGap); err != nil {
			return stageID, err
		}

		if lease, err = e.preparedLease(ctx, provider, profileID, namespace, reserved); err != nil {
			return stageID, err
		}
	}

	return stageID, step("route_ready", false)
}

// preparedLease requires the lab's lease to be the one just reserved, as serve-endpoint does.
func (e *labEngine) preparedLease(ctx context.Context, provider labruntime.RuntimeProvider, profileID, namespace string,
	reserved labops.ReserveResult) (control.LabLeaseInfo, error) {
	var lease control.LabLeaseInfo

	if err := e.within(ctx, provider, e.readTimeout, func(s labOps) (err error) {
		lease, err = s.LeaseInfo(profileID, namespace)
		return err
	}); err != nil {
		return lease, err
	}

	if !lease.Prepared || lease.ProfileID != profileID || lease.Namespace != namespace ||
		lease.ReservationID != reserved.Reservation.ID || lease.AuthorityID != reserved.AuthorityID {
		return lease, labruntime.Errorf(labops.CodeLeasePreparationUnconfirmed,
			"the helper holds no prepared lease for reservation "+reserved.Reservation.ID)
	}

	return lease, nil
}

// Reconnect checks the bound runtime's staged config before tearing down the current route.
func (e *labEngine) Reconnect(ctx context.Context, profileID, runtimeID string, step Step) (string, error) {
	current, err := e.Admit(OperationRequest{Kind: OpReconnect, ProfileID: profileID})
	if err != nil {
		return "", err
	}
	if current != runtimeID {
		return "", labruntime.Errorf(labruntime.CodeOwnershipMismatch, "the route binding changed")
	}
	_, _, rt, err := e.boundRuntime(profileID)
	if err != nil {
		return "", err
	}
	if rt.ID != runtimeID {
		return "", labruntime.Errorf(labruntime.CodeOwnershipMismatch, "the route binding changed")
	}
	provider, err := e.runtimeFor(rt)
	if err != nil {
		return "", err
	}
	if err := step("read_stage", false); err != nil {
		return "", err
	}
	var stage control.LabStageInfo
	if err := e.within(ctx, provider, e.readTimeout, func(s labOps) (err error) {
		stage, err = s.StageInfo(profileID)
		return err
	}); err != nil {
		return "", err
	}
	if !stage.Valid() || !stage.Compatible || stage.ProfileID != profileID || stage.Role != "" {
		return "", labruntime.Errorf(labruntime.CodeStageNotFound, "no compatible staged configuration")
	}
	if err := e.Disconnect(ctx, profileID, step); err != nil {
		return "", err
	}
	return e.Connect(ctx, profileID, runtimeID, stage.StageID, step)
}

// Disconnect undoes only what exists, so it also cleans up after a failed or uncertain connect.
func (e *labEngine) Disconnect(ctx context.Context, profileID string, step Step) error {
	if err := step("check_listeners", false); err != nil {
		return err
	}

	state, binding, rt, err := e.boundRuntime(profileID)
	if err != nil {
		return err
	}

	release, err := e.holdRecovery(profileID)
	if err != nil {
		return err
	}
	defer release()

	provider, err := e.runtimeFor(rt)
	if err != nil {
		return err
	}

	if err := step("find_reservation", false); err != nil {
		return err
	}

	hold, err := e.profileHold(ctx, provider, profileID)
	if err != nil {
		return err
	}

	if hold != nil {
		// The binding names the hold's lab, as serve-endpoint requires; a hold it does not name is
		// left for list-reservations and release-egress.
		if hold.Owner.RuntimeID != binding.RuntimeID || hold.Owner.Namespace != binding.Namespace ||
			hold.Owner.HelperEpoch != binding.HelperEpoch || hold.PublicKeySHA256 != rt.PublicKeySHA256 {
			return labruntime.Errorf(labruntime.CodeOwnershipMismatch, "the profile's hold and its runtime binding disagree")
		}

		if err := step("release_reservation", true); err != nil {
			return err
		}

		var released labops.ReleaseResult

		for i := 1; ; i++ {
			err := e.within(ctx, provider, e.stepTimeout, func(s labOps) (err error) {
				released, err = s.ReleaseEgress(hold.ID)
				return err
			})
			if err == nil {
				break
			}

			if labruntime.ErrorCode(err) != labops.CodeReservationBusy || i >= e.busyAttempts {
				return err
			}

			if err := pause(ctx, e.busyGap<<(i-1)); err != nil {
				return err
			}
		}

		if err := step("confirm_retirement", true); err != nil {
			return err
		}

		if !released.RevokedLease.GenerationRetired {
			return labruntime.Errorf(labops.CodeLeaseRevocationUnconfirmed, "the hold was released without a retired generation")
		}
	}

	// Right before the delete, as recovery's dropLeftover: a hold made meanwhile may ride on this lab.
	if err := step("recheck_reservation", false); err != nil {
		return err
	}

	if hold, err := e.profileHold(ctx, provider, profileID); err != nil {
		return err
	} else if hold != nil {
		return labruntime.Errorf(labops.CodeReservationHeld, "a hold for the profile appeared; its lab is left")
	}

	var lab *control.LabInfo

	if err := e.within(ctx, provider, e.readTimeout, func(s labOps) error {
		if _, _, err := s.CurrentRuntime(state); err != nil {
			return err
		}

		labs, err := s.ListLabs()
		if err != nil {
			return err
		}

		for _, item := range labs {
			if item.ProfileID == profileID {
				lab = &item
			}
		}

		return nil
	}); err != nil {
		return err
	}

	if lab != nil {
		// Without a record (an uncertain create) the helper's registry names the profile's lab.
		if binding.Namespace != "" && lab.Namespace != binding.Namespace {
			return labruntime.Errorf(labruntime.CodeOwnershipMismatch, "the helper's lab is not the one the binding names")
		}

		if err := step("delete_lab", true); err != nil {
			return err
		}

		retry := false

		if err := e.whileLabBusy(ctx, func() error {
			// Before every retry, as recovery's: a hold may appear while the helper was busy.
			if retry {
				if hold, err := e.profileHold(ctx, provider, profileID); err != nil {
					return err
				} else if hold != nil {
					return labruntime.Errorf(labops.CodeReservationHeld, "a hold for the profile appeared; its lab is left")
				}
			}
			retry = true

			return e.within(ctx, provider, e.stepTimeout, func(s labOps) error {
				_, err := s.DeleteLab(profileID, lab.Namespace)
				return err
			})
		}); err != nil {
			return err
		}
	}

	return step("disconnected", false)
}

// Unbind refuses while a hold or lab of the profile is left; it releases and deletes nothing itself.
func (e *labEngine) Unbind(ctx context.Context, profileID string, step Step) error {
	if err := step("check_route", false); err != nil {
		return err
	}

	state, _, rt, err := e.boundRuntime(profileID)
	if err != nil {
		return err
	}

	release, err := e.holdRecovery(profileID)
	if err != nil {
		return err
	}
	defer release()

	provider, err := e.runtimeFor(rt)
	if err != nil {
		return err
	}

	// After an unbind a disconnect has no runtime to release a hold through.
	if err := e.within(ctx, provider, e.readTimeout, func(s labOps) error {
		_, info, err := s.CurrentRuntime(state)
		if err != nil {
			return err
		}

		if err := labops.RequireSigningRuntime(rt, info); err != nil {
			return err
		}

		holds, err := s.ListReservations()
		if err != nil {
			return err
		}

		for _, hold := range holds.Reservations {
			if hold.Owner.ProfileID == profileID {
				return labruntime.Errorf(labops.CodeReservationHeld, "the profile still holds an address; disconnect it first")
			}
		}

		return nil
	}); err != nil {
		return err
	}

	if err := step("unbind", true); err != nil {
		return err
	}

	if err := e.within(ctx, provider, e.stepTimeout, func(s labOps) error {
		_, err := s.UnbindProfile(profileID)
		return err
	}); err != nil {
		return err
	}

	return step("unbound", false)
}

func (e *labEngine) boundRuntime(profileID string) (*control.RuntimeState, control.RuntimeBinding, control.TrustedRuntime, error) {
	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		return nil, control.RuntimeBinding{}, control.TrustedRuntime{}, err
	}

	binding, ok := state.Binding(profileID)
	if !ok {
		return nil, control.RuntimeBinding{}, control.TrustedRuntime{}, labruntime.Errorf(CodeProfileNotBound, "profile has no runtime binding")
	}

	rt, ok := trustedRuntime(state, binding.RuntimeID)
	if !ok {
		return nil, control.RuntimeBinding{}, control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted,
			"the profile's runtime is not trusted")
	}

	return state, binding, rt, nil
}

// holdRecovery keeps any serve-endpoint -recover from rebuilding the profile's route until release.
// It refuses while one supervises the profile or any of its endpoints listens, here or in another
// process: nothing here stops a listener. It checks again under the gate what Admit checked, since an
// endpoint may have started in between.
func (e *labEngine) holdRecovery(profileID string) (func(), error) {
	if id, ok := e.endpoints.activeFor(profileID); ok {
		return nil, labruntime.Errorf(CodeEndpointActive, fmt.Sprintf("endpoint %s is served; stop it first", id))
	}

	if e.deps.ReservationRoot == nil {
		return nil, labops.ReservationError(control.ErrReservationUnavailable)
	}

	root, err := e.deps.ReservationRoot()
	if err != nil {
		return nil, labops.ReservationError(errors.Join(control.ErrReservationUnavailable, err))
	}

	supervisor, err := control.LockProfileRecovery(root, profileID)
	if errors.Is(err, control.ErrProfileSupervised) {
		return nil, labruntime.Errorf(CodeEndpointActive, "a serve-endpoint -recover process supervises this profile; stop it first")
	}

	if err != nil {
		return nil, err
	}

	servingLocks := []io.Closer{supervisor}
	release := func() {
		for i := len(servingLocks) - 1; i >= 0; i-- {
			_ = servingLocks[i].Close()
		}
	}

	store, err := control.NewStore(filepath.Join(e.dataDir, "state.json"))
	if err != nil {
		release()
		return nil, err
	}

	for _, endpoint := range store.Endpoints() {
		if endpoint.ProfileID != profileID {
			continue
		}
		lock, err := control.LockEndpointServing(e.dataDir, endpoint.ID)
		if err != nil {
			release()
			if errors.Is(err, control.ErrEndpointServed) {
				return nil, labruntime.Errorf(CodeEndpointActive, fmt.Sprintf("endpoint %s is listening; stop it first", endpoint.ID))
			}
			return nil, err
		}
		servingLocks = append(servingLocks, lock)
	}

	return release, nil
}

func (e *labEngine) profileHold(ctx context.Context, provider labruntime.RuntimeProvider, profileID string) (*control.EgressReservation, error) {
	var hold *control.EgressReservation

	err := e.within(ctx, provider, e.readTimeout, func(s labOps) error {
		holds, err := s.ListReservations()
		if err != nil {
			return err
		}

		for _, item := range holds.Reservations {
			if item.Owner.ProfileID == profileID {
				hold = &item
			}
		}

		return nil
	})

	return hold, err
}

func requireHelperInterface(info control.LabHelperInfo) error {
	if info.Interface < control.LabHelperInterface {
		return labruntime.Errorf(CodeHelperIncompatible, "the runtime's helper is older than this app; update the runtime")
	}

	return nil
}
