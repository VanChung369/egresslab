// Package desktop runs the desktop controller's runtime observations and its operations, one
// mutation at a time, through the engine the lab CLI uses (labops).
package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type OperationKind string

const (
	OpTrustRuntime OperationKind = "trust_runtime"
	OpConnect      OperationKind = "connect_profile"
	OpDisconnect   OperationKind = "disconnect_profile"
	OpUnbind       OperationKind = "unbind_profile"
	OpStartProxy   OperationKind = "start_endpoint"
	OpStopProxy    OperationKind = "stop_endpoint"
	OpImportConfig OperationKind = "import_wireguard"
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
	ID          string          `json:"id"`
	Kind        OperationKind   `json:"kind"`
	Status      OperationStatus `json:"status"`
	ProfileID   string          `json:"profile_id,omitempty"`
	RuntimeID   string          `json:"runtime_id,omitempty"`
	StageID     string          `json:"stage_id,omitempty"`
	EndpointID  string          `json:"endpoint_id,omitempty"`
	Step        string          `json:"step"`
	ErrorCode   string          `json:"error_code,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	StartedAt   *time.Time      `json:"started_at,omitempty"`
	CompletedAt *time.Time      `json:"completed_at,omitempty"`
}

func (o Operation) active() bool { return o.Status == OpQueued || o.Status == OpRunning }

// OperationRequest is all the desktop may ask for: a kind and the IDs it names, and for an import
// the config, which only the running operation keeps, in memory. Commands, capabilities, namespaces
// and arguments never come from it.
type OperationRequest struct {
	Kind       OperationKind `json:"kind"`
	ProfileID  string        `json:"profile_id,omitempty"`
	RuntimeID  string        `json:"runtime_id,omitempty"`
	StageID    string        `json:"stage_id,omitempty"`
	EndpointID string        `json:"endpoint_id,omitempty"`
	Provider   string        `json:"provider,omitempty"`
	Target     string        `json:"target,omitempty"`
	Config     []byte        `json:"config,omitempty"`
}

// validate checks the shape only; Engine.Admit checks the request against local state.
func (r OperationRequest) validate() error {
	if r.EndpointID != "" && r.Kind != OpStartProxy && r.Kind != OpStopProxy {
		return errInvalidRequest
	}

	if len(r.Config) != 0 && r.Kind != OpImportConfig {
		return errInvalidRequest
	}

	switch r.Kind {
	case OpTrustRuntime:
		if r.ProfileID != "" || r.RuntimeID != "" || r.StageID != "" || r.Provider == "" {
			return errInvalidRequest
		}

	case OpConnect:
		if !control.ValidProfileID(r.ProfileID) || r.RuntimeID == "" || len(r.RuntimeID) > 128 ||
			(r.StageID != "" && !control.ValidStageID(r.StageID)) || r.Provider != "" || r.Target != "" {
			return errInvalidRequest
		}

	case OpDisconnect, OpUnbind:
		if !control.ValidProfileID(r.ProfileID) || r.RuntimeID != "" || r.StageID != "" || r.Provider != "" || r.Target != "" {
			return errInvalidRequest
		}

	case OpStartProxy, OpStopProxy:
		if !control.ValidEndpointID(r.EndpointID) || r.ProfileID != "" || r.RuntimeID != "" || r.StageID != "" ||
			r.Provider != "" || r.Target != "" {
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

// Step records the step about to run before it runs; an error stops the operation there.
// mutating marks a step whose failure may leave its change committed.
type Step func(name string, mutating bool) error

// Engine is what operations run on. Admit reads local files only, never a runtime.
type Engine interface {
	Admit(r OperationRequest) (runtimeID string, err error)
	TrustRuntime(ctx context.Context, provider, target string, step Step) (runtimeID string, err error)
	Connect(ctx context.Context, profileID, runtimeID, stageID string, step Step) (usedStageID string, err error)
	Disconnect(ctx context.Context, profileID string, step Step) error
	Unbind(ctx context.Context, profileID string, step Step) error
	StartEndpoint(ctx context.Context, endpointID string, step Step) error
	StopEndpoint(ctx context.Context, endpointID string, step Step) error
	ImportConfig(ctx context.Context, profileID, runtimeID string, config []byte, step Step) (stageID string, err error)
	Reconcile(ctx context.Context) Snapshot
	Refresh(ctx context.Context, last Snapshot, down map[string]string) Snapshot
}

// Desktop codes, next to the engine's own.
const (
	CodeInvalidRequest     = labruntime.CodeInvalidRequest
	CodeOperationActive    = "OPERATION_ACTIVE"
	CodeOperationStore     = "OPERATION_STORE_UNAVAILABLE"
	CodeOperationUnknown   = "OPERATION_NOT_FOUND"
	CodeEndpointActive     = "ENDPOINT_ACTIVE"
	CodeMonitorUnhealthy   = "MONITOR_UNHEALTHY"
	CodeProfileNotFound    = "PROFILE_NOT_FOUND"
	CodeProfileNotBound    = "PROFILE_NOT_BOUND"
	CodeHelperIncompatible = "HELPER_INCOMPATIBLE"
)

// freshRoutes is how long after a helper read the observer's round does not read the helpers again.
const freshRoutes = 5 * time.Second

var (
	errInvalidRequest  = labruntime.Errorf(CodeInvalidRequest, "invalid operation request")
	errOperationActive = labruntime.Errorf(CodeOperationActive, "another operation is queued or running")
	errStoreFailed     = labruntime.Errorf(CodeOperationStore, "the operation could not be recorded")
)

// definite: refusals that leave nothing changed, or a known state. Any other error of a mutating
// step may have committed (a killed helperctl reads as RUNTIME_UNAVAILABLE), so it is uncertain.
var definite = map[string]bool{
	labruntime.CodeAuthorizationDenied: true, labruntime.CodeOperationDisabled: true, labruntime.CodeInvalidRequest: true,
	labruntime.CodeLabBusy: true, labruntime.CodeLabNotFound: true, labruntime.CodeLabExists: true,
	labruntime.CodeLabLimit: true, labruntime.CodeLabFaulted: true, labruntime.CodeOwnershipMismatch: true,
	labruntime.CodeFirewallDrift: true, labruntime.CodeRecoveryRequired: true, labruntime.CodeKernelIncompatible: true,
	labruntime.CodeStageNotFound: true, labruntime.CodeUnderlayUnavailable: true, labruntime.CodeEvidenceUnavailable: true,
	labruntime.CodeRuntimeUntrusted: true, labruntime.CodeConfigInvalid: true,

	labops.CodeReservationBusy: true, labops.CodeReservationAuthorityExists: true, labops.CodeReservationAuthorityMismatch: true,
	labops.CodeReservationCollision: true, labops.CodeReservationHeld: true, labops.CodeReservationLimit: true,
	labops.CodeReservationExpired: true, labops.CodeReservationInvalid: true, labops.CodeReservationNotFound: true,
	labops.CodeReservationOwnerRetired: true, labops.CodeReservationReleaseInvalid: true,

	CodeOperationStore: true, CodeEndpointActive: true, CodeMonitorUnhealthy: true, CodeProfileNotFound: true,
	CodeProfileNotBound: true, CodeHelperIncompatible: true, CodeEndpointNotFound: true,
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

// Manager admits one operation at a time. It never holds mu across an engine call, so reads stay
// prompt while an operation runs.
type Manager struct {
	engine Engine
	now    func() time.Time

	// gate is shared with the runtime observer: runtime commands come from one of them at a time.
	gate *sync.Mutex

	reconcileTimeout time.Duration
	done             func() // after each operation or startup reconcile, once the gate is free

	mu       sync.Mutex
	store    *operationStore // nil when it could not be read
	active   bool
	snapshot Snapshot

	wg sync.WaitGroup
}

// NewManager marks the operations a stopped controller left queued or running as interrupted, never
// to run again, and reconciles once in the background; if there were any, nothing is admitted
// before that reconcile ends.
func NewManager(dataDir string, engine Engine, gate *sync.Mutex, now func() time.Time, done func()) *Manager {
	m := &Manager{engine: engine, now: now, gate: gate, reconcileTimeout: 2 * time.Minute, done: done}

	store, interrupted, err := openOperationStore(dataDir, now().UTC())
	if err != nil {
		log.Print("desktop operations unavailable: ", err)
	}

	m.store = store

	// Unreadable history may hide an interrupted operation too.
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
	if err := r.validate(); err != nil {
		return Operation{}, err
	}

	runtimeID, err := m.engine.Admit(r)
	if err != nil {
		return Operation{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.store == nil {
		return Operation{}, errStoreFailed
	}

	if m.active {
		return Operation{}, errOperationActive
	}

	op := storedOperation{
		Operation: Operation{
			ID: newOperationID(), Kind: r.Kind, Status: OpQueued, ProfileID: r.ProfileID, RuntimeID: runtimeID,
			StageID: r.StageID, EndpointID: r.EndpointID, Step: "queued", CreatedAt: m.now().UTC(),
		},
		Provider: r.Provider,
		Target:   r.Target,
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

// Wait is for tests: it returns once no operation or reconcile runs.
func (m *Manager) Wait() { m.wg.Wait() }

// save keeps the record in memory even when the write fails: a lost write must not turn a
// committed step into a failure. A restart then reads the operation as interrupted.
func (m *Manager) save(op storedOperation) error {
	m.mu.Lock()
	defer m.mu.Unlock()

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
	m.gate.Lock()
	defer m.gate.Unlock()

	started := m.now().UTC()
	op.Status, op.StartedAt, op.Step = OpRunning, &started, "starting"

	var err error

	mutating := false

	if m.save(op) != nil {
		err = errStoreFailed
	} else {
		step := func(name string, mut bool) error {
			mutating = false
			op.Step = name

			if m.save(op) != nil {
				return errStoreFailed
			}

			mutating = mut

			return nil
		}

		ctx := context.Background()

		switch op.Kind {
		case OpTrustRuntime:
			var runtimeID string
			if runtimeID, err = m.engine.TrustRuntime(ctx, op.Provider, op.Target, step); runtimeID != "" {
				op.RuntimeID = runtimeID
			}

		case OpConnect:
			var stageID string
			if stageID, err = m.engine.Connect(ctx, op.ProfileID, op.RuntimeID, op.StageID, step); stageID != "" {
				op.StageID = stageID
			}

		case OpDisconnect:
			err = m.engine.Disconnect(ctx, op.ProfileID, step)

		case OpUnbind:
			err = m.engine.Unbind(ctx, op.ProfileID, step)

		case OpStartProxy:
			err = m.engine.StartEndpoint(ctx, op.EndpointID, step)

		case OpStopProxy:
			err = m.engine.StopEndpoint(ctx, op.EndpointID, step)

		case OpImportConfig:
			var stageID string
			if stageID, err = m.engine.ImportConfig(ctx, op.ProfileID, op.RuntimeID, config, step); stageID != "" {
				op.StageID = stageID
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

	_ = m.save(op)

	m.finish()
}

// RefreshRoutes reads the helpers again for the last reconcile's routes, except on the runtimes the
// observer just found down. The caller holds the gate.
func (m *Manager) RefreshRoutes(ctx context.Context, runtimes RuntimeSnapshot) {
	m.mu.Lock()
	last := m.snapshot
	m.mu.Unlock()

	// The startup or operation reconcile that kicked this round has just read every helper, and this
	// round found nothing it would change.
	if last.ObservedAt != nil && last.clean() && runtimes.allOnline() {
		if age := m.now().Sub(*last.ObservedAt); age >= 0 && age < freshRoutes {
			return
		}
	}

	down := map[string]string{}

	for _, rt := range runtimes.Runtimes {
		switch rt.Status {
		case "online":
		case "untrusted":
			down[rt.ID] = labruntime.CodeRuntimeUntrusted
		case "incompatible":
			down[rt.ID] = CodeHelperIncompatible
		default:
			down[rt.ID] = labruntime.CodeRuntimeUnavailable
		}
	}

	ctx, cancel := context.WithTimeout(ctx, m.reconcileTimeout)
	snapshot := m.engine.Refresh(ctx, last, down)
	cancel()

	m.mu.Lock()
	m.snapshot = snapshot
	m.mu.Unlock()
}

// reconcile reads the helpers and the journal, never the operation history. The caller holds the gate.
func (m *Manager) reconcile() {
	ctx, cancel := context.WithTimeout(context.Background(), m.reconcileTimeout)
	snapshot := m.engine.Reconcile(ctx)
	cancel()

	m.mu.Lock()
	m.snapshot = snapshot
	m.mu.Unlock()
}

func (m *Manager) finish() {
	m.reconcile()

	m.mu.Lock()
	m.active = false
	m.mu.Unlock()
}

func (m *Manager) notify() {
	if m.done != nil {
		m.done()
	}
}
