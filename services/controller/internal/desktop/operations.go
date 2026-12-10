// Package desktop runs the desktop controller's operations, one at a time, through labops.
package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type OperationKind string

const (
	OpTrustRuntime          OperationKind = "trust_runtime"
	OpUntrust               OperationKind = "untrust_runtime"
	OpConnect               OperationKind = "connect_profile"
	OpConnectMonitoredRoute OperationKind = "connect_monitored_route"
	OpReconnect             OperationKind = "reconnect_profile"
	OpDisconnect            OperationKind = "disconnect_profile"
	OpUnbind                OperationKind = "unbind_profile"
	OpStartProxy            OperationKind = "start_endpoint"
	OpStopProxy             OperationKind = "stop_endpoint"
	OpImportConfig          OperationKind = "import_wireguard"
	OpDeleteProfile         OperationKind = "delete_profile"
	OpRotateCredentials     OperationKind = "rotate_credentials"
	OpRecoverProfile        OperationKind = "recover_profile"
	OpStartProfile          OperationKind = "start_profile_endpoints"
	OpStopProfile           OperationKind = "stop_profile_endpoints"
	OpCheckConnection       OperationKind = "check_connection"
)

type OperationStatus string

const (
	OpQueued      OperationStatus = "queued"
	OpRunning     OperationStatus = "running"
	OpSucceeded   OperationStatus = "succeeded"
	OpFailed      OperationStatus = "failed"
	OpUncertain   OperationStatus = "uncertain"
	OpInterrupted OperationStatus = "interrupted"
)

type Operation struct {
	ID           string          `json:"id"`
	Kind         OperationKind   `json:"kind"`
	Status       OperationStatus `json:"status"`
	ProfileID    string          `json:"profile_id,omitempty"`
	RuntimeID    string          `json:"runtime_id,omitempty"`
	StageID      string          `json:"stage_id,omitempty"`
	StageRole    string          `json:"stage_role,omitempty"`
	EndpointID   string          `json:"endpoint_id,omitempty"`
	EgressIP     string          `json:"egress_ip,omitempty"`
	Attempt      int             `json:"attempt,omitempty"`
	AttemptLimit int             `json:"attempt_limit,omitempty"`
	Step         string          `json:"step"`
	ErrorCode    string          `json:"error_code,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	StartedAt    *time.Time      `json:"started_at,omitempty"`
	CompletedAt  *time.Time      `json:"completed_at,omitempty"`
}

func (o Operation) active() bool { return o.Status == OpQueued || o.Status == OpRunning }

// listenerOnly operations stay in memory: what most change ends with the process, and a controller
// from before them refuses a history with an endpoint ID, a rotation's included.
func (o Operation) listenerOnly() bool {
	return o.EndpointID != "" || o.Kind == OpStartProfile || o.Kind == OpStopProfile
}

type OperationRequest struct {
	Kind       OperationKind `json:"kind"`
	ProfileID  string        `json:"profile_id,omitempty"`
	RuntimeID  string        `json:"runtime_id,omitempty"`
	StageID    string        `json:"stage_id,omitempty"`
	StageRole  string        `json:"stage_role,omitempty"`
	EndpointID string        `json:"endpoint_id,omitempty"`
	Provider   string        `json:"provider,omitempty"`
	Target     string        `json:"target,omitempty"`
	Config     []byte        `json:"config,omitempty"`
	CheckURL   string        `json:"check_url,omitempty"`
}

// validate checks the shape only; Engine.Admit checks the request against local state.
func (r OperationRequest) validate() error {
	if r.EndpointID != "" && r.Kind != OpStartProxy && r.Kind != OpStopProxy && r.Kind != OpRotateCredentials &&
		r.Kind != OpCheckConnection {
		return errInvalidRequest
	}

	if r.CheckURL != "" && r.Kind != OpCheckConnection {
		return errInvalidRequest
	}

	if len(r.Config) != 0 && r.Kind != OpImportConfig {
		return errInvalidRequest
	}
	if r.StageRole != "" && (r.Kind != OpImportConfig || !control.ValidRouteStageRole(r.StageRole)) {
		return errInvalidRequest
	}

	switch r.Kind {
	case OpTrustRuntime:
		if r.ProfileID != "" || r.RuntimeID != "" || r.StageID != "" || r.Provider == "" {
			return errInvalidRequest
		}

	case OpUntrust:
		if !control.ValidRuntimeID(r.RuntimeID) || r.ProfileID != "" || r.StageID != "" || r.Provider != "" || r.Target != "" {
			return errInvalidRequest
		}

	case OpConnect:
		if !control.ValidProfileID(r.ProfileID) || r.RuntimeID == "" || len(r.RuntimeID) > 128 ||
			(r.StageID != "" && !control.ValidStageID(r.StageID)) || r.Provider != "" || r.Target != "" {
			return errInvalidRequest
		}

	case OpConnectMonitoredRoute:
		if !control.ValidProfileID(r.ProfileID) || !control.ValidRuntimeID(r.RuntimeID) ||
			r.StageID != "" || r.Provider != "" || r.Target != "" {
			return errInvalidRequest
		}

	case OpReconnect, OpDisconnect, OpUnbind, OpDeleteProfile, OpStartProfile, OpStopProfile:
		if !control.ValidProfileID(r.ProfileID) || r.RuntimeID != "" || r.StageID != "" || r.Provider != "" || r.Target != "" {
			return errInvalidRequest
		}

	case OpStartProxy, OpStopProxy, OpRotateCredentials:
		if !control.ValidEndpointID(r.EndpointID) || r.ProfileID != "" || r.RuntimeID != "" || r.StageID != "" ||
			r.Provider != "" || r.Target != "" {
			return errInvalidRequest
		}

	case OpCheckConnection:
		if !control.ValidEndpointID(r.EndpointID) || !validCheckURL(r.CheckURL) || r.ProfileID != "" || r.RuntimeID != "" ||
			r.StageID != "" || r.Provider != "" || r.Target != "" {
			return errInvalidRequest
		}

	case OpImportConfig:
		if !control.ValidProfileID(r.ProfileID) || !control.ValidRuntimeID(r.RuntimeID) || r.StageID != "" ||
			r.Provider != "" || r.Target != "" || len(r.Config) == 0 || len(r.Config) > control.MaxWireGuardConfigBytes {
			return errInvalidRequest
		}

	default:
		return errInvalidRequest
	}

	return nil
}

type Step func(name string, mutating bool) error

type routeConfigImporter interface {
	ImportRouteConfig(ctx context.Context, profileID, runtimeID, role string, config []byte, step Step) (stageID string, err error)
}

// Engine's Admit reads local files only, never a runtime.
type Engine interface {
	Admit(r OperationRequest) (runtimeID string, err error)
	TrustRuntime(ctx context.Context, provider, target string, step Step) (runtimeID string, err error)
	Untrust(ctx context.Context, runtimeID string, step Step) error
	Connect(ctx context.Context, profileID, runtimeID, stageID string, step Step) (usedStageID string, err error)
	Disconnect(ctx context.Context, profileID string, step Step) error
	Unbind(ctx context.Context, profileID string, step Step) error
	StartEndpoint(ctx context.Context, endpointID string, step Step) error
	StopEndpoint(ctx context.Context, endpointID string, step Step) error
	SignalStop(op Operation)
	ImportConfig(ctx context.Context, profileID, runtimeID string, config []byte, step Step) (stageID string, err error)
	DeleteProfile(ctx context.Context, profileID string, step Step) error
	RotateCredentials(ctx context.Context, endpointID string, step Step) error
	StartProfileEndpoints(ctx context.Context, profileID string, step Step) error
	StopProfileEndpoints(ctx context.Context, profileID string, step Step) error
	CheckConnection(ctx context.Context, endpointID, checkURL string, step Step) (egressIP string, err error)
	Reconcile(ctx context.Context) Snapshot
	Refresh(ctx context.Context, last Snapshot, down map[string]string) Snapshot
}

const (
	CodeInvalidRequest      = labruntime.CodeInvalidRequest
	CodeOperationActive     = "OPERATION_ACTIVE"
	CodeOperationStore      = "OPERATION_STORE_UNAVAILABLE"
	CodeStateStore          = "STATE_STORE_UNAVAILABLE"
	CodeOperationUnknown    = "OPERATION_NOT_FOUND"
	CodeEndpointActive      = "ENDPOINT_ACTIVE"
	CodeMonitorUnhealthy    = "MONITOR_UNHEALTHY"
	CodeProfileNotFound     = labops.CodeProfileNotFound
	CodeProfileNotBound     = "PROFILE_NOT_BOUND"
	CodeHelperIncompatible  = "HELPER_INCOMPATIBLE"
	CodeRuntimeHoldsAddress = labops.CodeRuntimeReservationHeld
)

// freshRoutes is how long after a helper read the observer's round does not read the helpers again.
const freshRoutes = 5 * time.Second

var (
	errInvalidRequest  = labruntime.Errorf(CodeInvalidRequest, "invalid operation request")
	errOperationActive = labruntime.Errorf(CodeOperationActive, "another operation is queued or running")
	errStoreFailed     = labruntime.Errorf(CodeOperationStore, "the operation could not be recorded")

	errPreviousStepUnrecorded = labruntime.Errorf(labruntime.CodeStateUncertain, "the previous step may have changed state")
)

// definite: refusals that leave nothing changed, or a known state. Any other error of a mutating
// step may have committed (a killed helperctl reads as RUNTIME_UNAVAILABLE), so it is uncertain.
var definite = map[string]bool{
	labruntime.CodeAuthorizationDenied: true, labruntime.CodeOperationDisabled: true, labruntime.CodeInvalidRequest: true,
	labruntime.CodeLabBusy: true, labruntime.CodeLabNotFound: true, labruntime.CodeLabExists: true,
	labruntime.CodeLabLimit: true, labruntime.CodeLabFaulted: true, labruntime.CodeOwnershipMismatch: true,
	labruntime.CodeFirewallDrift: true, labruntime.CodeRecoveryRequired: true, labruntime.CodeKernelIncompatible: true,
	labruntime.CodeStageNotFound: true, labruntime.CodeUnderlayUnavailable: true, labruntime.CodeEvidenceUnavailable: true,
	labruntime.CodeRuntimeUntrusted: true, labruntime.CodeConfigInvalid: true, labops.CodeRuntimeInUse: true,
	CodeRuntimeHoldsAddress: true,

	labops.CodeReservationBusy: true, labops.CodeReservationAuthorityExists: true, labops.CodeReservationAuthorityMismatch: true,
	labops.CodeReservationCollision: true, labops.CodeReservationHeld: true, labops.CodeReservationLimit: true,
	labops.CodeReservationExpired: true, labops.CodeReservationInvalid: true, labops.CodeReservationNotFound: true,
	labops.CodeReservationOwnerRetired: true, labops.CodeReservationReleaseInvalid: true,
	labops.CodeProfileBound: true, labops.CodeProfileSupervised: true, labops.CodeProfileHasEndpoints: true,
	labops.CodeRouteUnsupported: true, labops.CodeRuntimeMaintenancePending: true, labops.CodeRuntimeMaintenanceInvalid: true,

	CodeOperationStore: true, CodeStateStore: true, CodeEndpointActive: true, CodeMonitorUnhealthy: true, CodeProfileNotFound: true,
	CodeProfileNotBound: true, CodeHelperIncompatible: true, CodeEndpointNotFound: true, CodeCredentialsBusy: true,
	CodeProfileRecovering: true, CodeRecoveryExhausted: true, CodeRecoveryPolicyUnavailable: true,
	CodeEndpointNotServed: true, CodeCheckFailed: true, CodeEgressMismatch: true,
}

func classify(err error, mutating bool) (OperationStatus, string) {
	if err == nil {
		return OpSucceeded, ""
	}

	code := labruntime.ErrorCode(err)
	if !mutating || definite[code] {
		return OpFailed, code
	}

	return OpUncertain, code
}

func newOperationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}

	return "op_" + hex.EncodeToString(b[:])
}

// Manager never holds mu across an engine call, so reads stay prompt while an operation runs.
type Manager struct {
	engine Engine
	now    func() time.Time
	ctx    context.Context

	// gate is shared with the runtime observer: runtime commands come from one of them at a time.
	gate *sync.Mutex

	reconcileTimeout time.Duration
	done             func() // after each operation or startup reconcile, once the gate is free

	events *eventLog  // nil: nothing is recorded
	ips    *ipHistory // nil: no address history is kept

	mu       sync.Mutex
	store    *operationStore // nil when it could not be read
	active   bool
	snapshot Snapshot
	held     Snapshot // the last snapshot that read the journal: holds are compared with it
	routed   Snapshot // the last snapshot that read the bindings: routes are compared with it
	changed  bool     // a tracked operation ended after snapshot was read

	wg     sync.WaitGroup
	closed atomic.Bool // shutting down: nothing more is admitted; read under mu, set without it
}

func NewManager(dataDir string, engine Engine, gate *sync.Mutex, now func() time.Time, done func()) *Manager {
	return newManager(dataDir, engine, gate, now, done, nil, nil)
}

func newManager(dataDir string, engine Engine, gate *sync.Mutex, now func() time.Time, done func(), events *eventLog,
	ips *ipHistory) *Manager {
	return newManagerContext(context.Background(), dataDir, engine, gate, now, done, events, ips)
}

func newManagerContext(ctx context.Context, dataDir string, engine Engine, gate *sync.Mutex, now func() time.Time, done func(), events *eventLog,
	ips *ipHistory) *Manager {
	m := &Manager{engine: engine, now: now, ctx: ctx, gate: gate, reconcileTimeout: 2 * time.Minute, done: done, events: events, ips: ips}

	store, interrupted, err := openOperationStore(dataDir, now().UTC())
	if err != nil {
		log.Print("desktop operations unavailable: ", err)
	}

	m.store = store

	blocking := interrupted > 0 || err != nil
	m.active = blocking

	m.wg.Go(func() {
		defer m.notify()
		m.gate.Lock()
		defer m.gate.Unlock()

		if blocking {
			m.finish()
		} else {
			m.reconcile()
		}
	})

	return m
}

func (m *Manager) Submit(r OperationRequest) (Operation, error) {
	if err := m.ctx.Err(); err != nil {
		return Operation{}, err
	}
	if err := r.validate(); err != nil {
		return Operation{}, err
	}

	runtimeID, err := m.engine.Admit(r)
	if err != nil {
		return Operation{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed.Load() {
		return Operation{}, context.Canceled
	}

	if m.store == nil {
		return Operation{}, errStoreFailed
	}

	if m.active {
		return Operation{}, errOperationActive
	}

	op := storedOperation{
		Operation: Operation{
			ID: newOperationID(), Kind: r.Kind, Status: OpQueued, ProfileID: r.ProfileID, RuntimeID: runtimeID,
			StageID: r.StageID, StageRole: r.StageRole, EndpointID: r.EndpointID, Step: "queued", CreatedAt: m.now().UTC(),
		},
		Provider: r.Provider,
		Target:   r.Target,
		CheckURL: r.CheckURL,
	}

	// No 202 without a durable record.
	if err := m.store.put(op); err != nil {
		log.Print("desktop operation not recorded: ", err)
		return Operation{}, errStoreFailed
	}

	m.active = true
	m.wg.Go(func() { m.run(op, r.Config) })

	return op.Operation, nil
}

func (m *Manager) Operations() ([]Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.store == nil {
		return nil, errStoreFailed
	}

	return m.store.list(), nil
}

func (m *Manager) tunnelImports() []TunnelImport {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.store == nil {
		return nil
	}
	return append([]TunnelImport(nil), m.store.imports...)
}

func (m *Manager) Operation(id string) (Operation, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.store == nil {
		return Operation{}, false, errStoreFailed
	}

	op, ok := m.store.get(id)

	return op, ok, nil
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.snapshot
}

// Wait is for tests.
func (m *Manager) Wait() { m.wg.Wait() }

// await admits nothing more and waits, within ctx, for the operation and the reconcile running.
func (m *Manager) await(ctx context.Context) error {
	m.closed.Store(true)

	done := make(chan struct{})
	go func() {
		// An admission still holding mu, through its record's sync, has added itself once mu is free.
		m.mu.Lock()
		m.mu.Unlock()
		m.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	default:
	}

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return labruntime.Errorf(labruntime.CodeStateUncertain, "the running operation did not end in time")
	}
}

// save keeps the record in memory even when the write fails: a lost write must not turn a
// committed step into a failure. A restart then reads the operation as interrupted.
func (m *Manager) save(op storedOperation) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.saveLocked(op)
}

func (m *Manager) saveLocked(op storedOperation) error {
	err := m.store.put(op)
	if err != nil {
		m.store.keep(op)
		log.Print("desktop operation not recorded: ", err)
	}

	return err
}

func (m *Manager) run(op storedOperation, config []byte) {
	defer clear(config)
	defer m.notify()

	// A stop takes effect before it waits for the gate, which a recovery may hold for minutes.
	if op.Kind == OpStopProxy || op.Kind == OpStopProfile {
		m.engine.SignalStop(op.Operation)
	}

	m.gate.Lock()
	defer m.gate.Unlock()

	started := m.now().UTC()
	op.Status, op.StartedAt, op.Step = OpRunning, &started, "starting"

	var err error

	mutating := false

	if m.save(op) != nil {
		err = errStoreFailed
	} else {
		m.events.operation(op.Operation)

		step := func(name string, mut bool) error {
			op.Step = name

			if m.save(op) != nil {
				if mutating {
					return errPreviousStepUnrecorded
				}
				return errStoreFailed
			}

			mutating = mut

			return nil
		}

		ctx := m.ctx

		switch op.Kind {
		case OpTrustRuntime:
			var runtimeID string
			if runtimeID, err = m.engine.TrustRuntime(ctx, op.Provider, op.Target, step); runtimeID != "" {
				op.RuntimeID = runtimeID
			}

		case OpUntrust:
			err = m.engine.Untrust(ctx, op.RuntimeID, step)

		case OpConnect:
			var stageID string
			if stageID, err = m.engine.Connect(ctx, op.ProfileID, op.RuntimeID, op.StageID, step); stageID != "" {
				op.StageID = stageID
			}

		case OpConnectMonitoredRoute:
			connector, ok := m.engine.(monitoredRouteConnector)
			if !ok {
				err = labruntime.Errorf(labruntime.CodeOperationDisabled, "monitored route connect is unavailable")
				break
			}
			err = connector.ConnectMonitoredRoute(ctx, op.ProfileID, op.RuntimeID, step)

		case OpReconnect:
			reconnector, ok := m.engine.(interface {
				Reconnect(context.Context, string, string, Step) (string, error)
			})
			if !ok {
				err = labruntime.Errorf(labruntime.CodeOperationDisabled, "reconnect is unavailable")
				break
			}
			op.StageID, err = reconnector.Reconnect(ctx, op.ProfileID, op.RuntimeID, step)

		case OpDisconnect:
			err = m.engine.Disconnect(ctx, op.ProfileID, step)

		case OpUnbind:
			err = m.engine.Unbind(ctx, op.ProfileID, step)

		case OpStartProxy:
			err = m.engine.StartEndpoint(ctx, op.EndpointID, step)

		case OpStopProxy:
			err = m.engine.StopEndpoint(ctx, op.EndpointID, step)

		case OpDeleteProfile:
			err = m.engine.DeleteProfile(ctx, op.ProfileID, step)

		case OpRotateCredentials:
			err = m.engine.RotateCredentials(ctx, op.EndpointID, step)

		case OpStartProfile:
			err = m.engine.StartProfileEndpoints(ctx, op.ProfileID, step)

		case OpStopProfile:
			err = m.engine.StopProfileEndpoints(ctx, op.ProfileID, step)

		case OpCheckConnection:
			op.EgressIP, err = m.engine.CheckConnection(ctx, op.EndpointID, op.CheckURL, step)

		case OpImportConfig:
			if op.StageRole == "" {
				op.StageID, err = m.engine.ImportConfig(ctx, op.ProfileID, op.RuntimeID, config, step)
			} else if importer, ok := m.engine.(routeConfigImporter); ok {
				op.StageID, err = importer.ImportRouteConfig(ctx, op.ProfileID, op.RuntimeID, op.StageRole, config, step)
			} else {
				err = labruntime.Errorf(labruntime.CodeOperationDisabled, "route import is unavailable")
			}

		default:
			err = errInvalidRequest
		}
	}

	completed := m.now().UTC()
	op.Status, op.ErrorCode = classify(err, mutating)
	op.CompletedAt = &completed

	if err != nil && !errors.Is(err, errStoreFailed) {
		log.Printf("desktop operation %s %s at %s: %v", op.Kind, op.Status, op.Step, err)
	}

	// Reconciliation observes the effects after CompletedAt. Publish the terminal status and
	// reopen admission together so a caller can start its next step once it sees success.
	m.reconcile()
	m.mu.Lock()
	_ = m.saveLocked(op)
	m.active = false
	m.mu.Unlock()

	m.events.operation(op.Operation)
}

// RefreshRoutes skips the runtimes the observer just found down. The caller holds the gate.
func (m *Manager) RefreshRoutes(ctx context.Context, runtimes RuntimeSnapshot) {
	m.mu.Lock()
	last, changed := m.snapshot, m.changed
	m.changed = false
	m.mu.Unlock()

	// The startup or operation reconcile that kicked this round has just read every helper, and this
	// round found nothing it would change. A tracked operation reconciles nothing when it ends.
	if !changed && last.ObservedAt != nil && last.clean() && runtimes.allOnline() {
		if age := m.now().Sub(*last.ObservedAt); age >= 0 && age < freshRoutes {
			return
		}
	}

	down := map[string]string{}

	for _, rt := range runtimes.Runtimes {
		switch rt.Status {
		case RuntimeOnline:
		case RuntimeUntrusted:
			down[rt.ID] = labruntime.CodeRuntimeUntrusted
		case RuntimeIncompatible:
			down[rt.ID] = CodeHelperIncompatible
		default:
			down[rt.ID] = labruntime.CodeRuntimeUnavailable
		}
	}

	ctx, cancel := context.WithTimeout(ctx, m.reconcileTimeout)
	snapshot := m.engine.Refresh(ctx, last, down)
	cancel()

	m.observed(snapshot)
}

// reconcile never reads the operation history. The caller holds the gate.
func (m *Manager) reconcile() {
	ctx, cancel := context.WithTimeout(m.ctx, m.reconcileTimeout)
	snapshot := m.engine.Reconcile(ctx)
	cancel()

	m.observed(snapshot)
}

func (m *Manager) observed(snapshot Snapshot) {
	m.mu.Lock()
	routed, held := m.routed, m.held
	m.snapshot = snapshot

	if snapshot.ObservedAt != nil && snapshot.ErrorCode == "" {
		m.routed = snapshot
	}

	if snapshot.ObservedAt != nil && snapshot.JournalErrorCode == "" {
		m.held = snapshot
	}
	m.mu.Unlock()

	m.events.routes(routed, snapshot)
	m.events.holds(held, snapshot)
	m.ips.routes(held, snapshot)
}

func (m *Manager) finish() {
	m.reconcile()

	m.mu.Lock()
	m.active = false
	m.mu.Unlock()
}

// trackedOperation records a recovery the controller runs on its own: Submit admits nothing for it
// and refuses nothing because of it. None of its mutating steps runs unrecorded.
type trackedOperation struct {
	m        *Manager
	op       storedOperation
	mutating bool
}

func (m *Manager) track(kind OperationKind, profileID string) *trackedOperation {
	now := m.now().UTC()

	t := &trackedOperation{m: m, op: storedOperation{Operation: Operation{
		ID: newOperationID(), Kind: kind, Status: OpRunning, ProfileID: profileID, Step: "starting", CreatedAt: now, StartedAt: &now,
	}}}

	// Unrecorded, it still starts: its first mutating step is refused unless recorded by then.
	_ = t.save()
	m.events.operation(t.op.Operation)

	return t
}

func (t *trackedOperation) save() error {
	t.m.mu.Lock()
	stored := t.m.store != nil
	t.m.mu.Unlock()

	if !stored || t.m.save(t.op) != nil {
		return errStoreFailed
	}

	return nil
}

// step records the next step; a mutating one counts as such only once recorded, as for Submit's. A
// record lost after a mutating step leaves that step's outcome unknown.
func (t *trackedOperation) step(name string, mutating bool) error {
	if t == nil {
		return nil
	}

	t.op.Step = name

	if err := t.save(); err != nil {
		if t.mutating {
			return errPreviousStepUnrecorded
		}
		return err
	}

	t.mutating = mutating

	return nil
}

// recordAttempt records the attempt at the step about to change the runtime: a Double-hop release, a
// Single-hop attempt.
func (t *trackedOperation) recordAttempt(used, limit int) error {
	if t == nil {
		return nil
	}
	t.op.Attempt, t.op.AttemptLimit = used, limit
	if err := t.step(t.op.Step, true); err != nil {
		return err
	}
	t.m.events.operation(t.op.Operation)
	return nil
}

func (t *trackedOperation) finish(ctx context.Context, err error) {
	if t == nil {
		return
	}

	if errors.Is(err, labops.ErrRecoveryExceeded) {
		err = labruntime.Errorf(CodeRecoveryExhausted, err.Error())
	}

	completed := t.m.now().UTC()
	t.op.CompletedAt = &completed

	if err != nil && ctx.Err() != nil {
		t.op.Status, t.op.ErrorCode = OpInterrupted, ""
	} else {
		t.op.Status, t.op.ErrorCode = classify(err, t.mutating)
	}

	if err != nil {
		log.Printf("desktop operation %s %s at %s: %v", t.op.Kind, t.op.Status, t.op.Step, err)
	}

	_ = t.save()
	t.m.events.operation(t.op.Operation)

	t.m.mu.Lock()
	t.m.changed = true
	t.m.mu.Unlock()

	t.m.notify()
}

func (m *Manager) notify() {
	if m.done != nil {
		m.done()
	}
}
