package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const testProfile = "profile_0123456789abcdef"

type fakeEngine struct {
	mu    sync.Mutex
	calls []string

	connect    func(ctx context.Context, step Step) (string, error)
	disconnect func(ctx context.Context, step Step) error
	stage      func(config []byte, step Step) (string, error)
	reconcile  func()
	snapshot   Snapshot
	down       map[string]string
}

func (f *fakeEngine) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeEngine) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeEngine) Admit(r OperationRequest) (string, error) {
	f.record("admit")
	if r.Kind == OpUntrust {
		return r.RuntimeID, nil
	}

	return "runtime_00000000000000000000000000000001", nil
}

func (f *fakeEngine) TrustRuntime(ctx context.Context, provider, target string, step Step) (string, error) {
	f.record("trust")
	return "", step("trust_runtime", true)
}

func (f *fakeEngine) Connect(ctx context.Context, profileID, runtimeID, stageID string, step Step) (string, error) {
	f.record("connect")
	if f.connect != nil {
		return f.connect(ctx, step)
	}
	return "", nil
}

func (f *fakeEngine) Disconnect(ctx context.Context, profileID string, step Step) error {
	f.record("disconnect")
	if f.disconnect != nil {
		return f.disconnect(ctx, step)
	}
	return nil
}

func (f *fakeEngine) Untrust(ctx context.Context, runtimeID string, step Step) error {
	f.record("untrust " + runtimeID)
	return step("untrust_runtime", true)
}

func (f *fakeEngine) Unbind(ctx context.Context, profileID string, step Step) error {
	f.record("unbind")
	return step("unbind", true)
}

func (f *fakeEngine) StartEndpoint(ctx context.Context, endpointID string, step Step) error {
	f.record("start_endpoint")
	return step("listening", false)
}

func (f *fakeEngine) StopEndpoint(ctx context.Context, endpointID string, step Step) error {
	f.record("stop_endpoint")
	return step("stop_listener", true)
}

func (f *fakeEngine) SignalStop(op Operation) { f.record("signal_stop " + string(op.Kind)) }

func (f *fakeEngine) ImportConfig(ctx context.Context, profileID, runtimeID string, config []byte, step Step) (string, error) {
	f.record("import")
	if f.stage != nil {
		return f.stage(config, step)
	}
	return "", step("stage_config", true)
}

func (f *fakeEngine) DeleteProfile(ctx context.Context, profileID string, step Step) error {
	f.record("delete_profile")
	return step("delete_profile", true)
}

func (f *fakeEngine) RotateCredentials(ctx context.Context, endpointID string, step Step) error {
	f.record("rotate_credentials")
	return step("rotate_credentials", true)
}

func (f *fakeEngine) StartProfileEndpoints(ctx context.Context, profileID string, step Step) error {
	f.record("start_profile_endpoints")
	return step("listening", false)
}

func (f *fakeEngine) StopProfileEndpoints(ctx context.Context, profileID string, step Step) error {
	f.record("stop_profile_endpoints")
	return step("stop_listener", true)
}

func (f *fakeEngine) CheckConnection(ctx context.Context, endpointID, checkURL string, step Step) (string, error) {
	f.record("check_connection " + checkURL)
	return "192.0.2.1", step("request", false)
}

func (f *fakeEngine) Reconcile(ctx context.Context) Snapshot {
	f.record("reconcile")
	if f.reconcile != nil {
		f.reconcile()
	}
	return f.snapshot
}

func (f *fakeEngine) Refresh(ctx context.Context, last Snapshot, down map[string]string) Snapshot {
	f.record("refresh")
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
	return last
}

// newTestManager runs releases before waiting for the manager, so a failed test cannot hang on a
// blocked engine.
func newTestManager(t *testing.T, dir string, engine Engine, releases ...func()) *Manager {
	t.Helper()
	m := NewManager(dir, engine, &sync.Mutex{}, time.Now, nil)
	t.Cleanup(func() {
		for _, release := range releases {
			release()
		}
		m.Wait()
	})
	return m
}

// blocker's release is safe to call twice.
func blocker() (<-chan struct{}, func()) {
	ch := make(chan struct{})
	return ch, sync.OnceFunc(func() { close(ch) })
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for ", what)
		}
	}
}

func readStored(t *testing.T, dir string) []storedOperation {
	t.Helper()

	data, err := control.ReadStateFile(filepath.Join(dir, operationsFile))
	if err != nil {
		t.Fatal(err)
	}

	var file operationFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}

	return file.Operations
}

func failWrites(t *testing.T) {
	t.Helper()

	failing.Store(true)
	t.Cleanup(func() { failing.Store(false) })
}

var failing atomic.Bool

func init() {
	replace := replaceFile
	replaceFile = func(tmp, path string) error {
		if failing.Load() {
			return errors.New("write refused")
		}
		return replace(tmp, path)
	}
}

var connectRequest = OperationRequest{Kind: OpConnect, ProfileID: testProfile, RuntimeID: "runtime_00000000000000000000000000000001"}

func TestTunnelImportsOutliveOperationHistory(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	imported := func(role string) storedOperation {
		return storedOperation{Operation: Operation{
			ID: newOperationID(), Kind: OpImportConfig, Status: OpSucceeded, ProfileID: testProfile,
			RuntimeID: connectRequest.RuntimeID, StageID: testStage, StageRole: role, CreatedAt: now,
		}}
	}
	legacy := operationFile{Version: 1, Operations: []storedOperation{imported(control.RouteStageRoleEntry)}}
	if err := writeJSONFile(filepath.Join(dir, operationsFile), legacy); err != nil {
		t.Fatal(err)
	}
	store, _, err := openOperationStore(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.put(imported(control.RouteStageRoleExit)); err != nil {
		t.Fatal(err)
	}
	for range keptOperations {
		if err := store.put(storedOperation{Operation: Operation{
			ID: newOperationID(), Kind: OpConnect, Status: OpSucceeded, CreatedAt: now,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	store, _, err = openOperationStore(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []TunnelImport{
		{ProfileID: testProfile, RuntimeID: connectRequest.RuntimeID, StageRole: control.RouteStageRoleEntry},
		{ProfileID: testProfile, RuntimeID: connectRequest.RuntimeID, StageRole: control.RouteStageRoleExit},
	}
	if !slices.Equal(store.imports, want) {
		t.Fatalf("import inventory = %+v, want %+v", store.imports, want)
	}
	if slices.ContainsFunc(store.list(), func(op Operation) bool { return op.Kind == OpImportConfig }) {
		t.Fatal("test did not evict all import operations")
	}
	if err := store.put(storedOperation{Operation: Operation{
		ID: newOperationID(), Kind: OpDeleteProfile, Status: OpSucceeded, ProfileID: testProfile, CreatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	store, _, err = openOperationStore(dir, now)
	if err != nil || len(store.imports) != 0 {
		t.Fatalf("deleted profile's imports remained: %+v (%v)", store, err)
	}
}

func TestStateFilesRefuseRepeatedKeys(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, operationsFile), []byte(`{"version":1,"operations":[],"Operations":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openOperationStore(dir, time.Now()); err == nil {
		t.Error("the operation store read a repeated key")
	}

	path := filepath.Join(dir, "record.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var record struct {
		Version int `json:"version"`
	}
	if _, err := readJSONFile(path, &record); err == nil {
		t.Errorf("a state file with a repeated key read as %+v", record)
	}
}

func TestSubmitRecordsTheIntentFirst(t *testing.T) {
	dir := t.TempDir()
	blocked, release := blocker()
	engine := &fakeEngine{connect: func(ctx context.Context, step Step) (string, error) {
		<-blocked
		return "", nil
	}}

	m := newTestManager(t, dir, engine, release)

	op, err := m.Submit(connectRequest)
	if err != nil {
		t.Fatal(err)
	}

	stored := readStored(t, dir)
	if len(stored) != 1 || stored[0].ID != op.ID || op.Status != OpQueued {
		t.Fatalf("stored %+v for %+v", stored, op)
	}

	release()
	m.Wait()

	if got, _, _ := m.Operation(op.ID); got.Status != OpSucceeded || got.CompletedAt == nil {
		t.Fatalf("finished operation: %+v", got)
	}
}

func TestSubmitRefusedWithoutADurableRecord(t *testing.T) {
	dir := t.TempDir()
	engine := &fakeEngine{}
	m := newTestManager(t, dir, engine)

	failWrites(t)

	if _, err := m.Submit(connectRequest); labruntime.ErrorCode(err) != CodeOperationStore {
		t.Fatalf("submit: %v", err)
	}

	m.Wait()

	if ops, _ := m.Operations(); len(ops) != 0 || slices.Contains(engine.Calls(), "connect") {
		t.Fatalf("operations %+v, calls %v", ops, engine.Calls())
	}
}

func TestUnreadableHistoryRefusesOperations(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, operationsFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	engine := &fakeEngine{}
	m := newTestManager(t, dir, engine)
	m.Wait()

	if _, err := m.Submit(connectRequest); labruntime.ErrorCode(err) != CodeOperationStore {
		t.Fatalf("submit: %v", err)
	}

	// It may hide an interrupted operation, so state is reconciled anyway.
	if calls := engine.Calls(); !slices.Equal(calls, []string{"reconcile", "admit"}) {
		t.Fatalf("calls %v", calls)
	}
}

func TestRestartInterruptsWithoutReplay(t *testing.T) {
	dir := t.TempDir()
	created := time.Unix(100, 0).UTC()

	ops := []storedOperation{
		{Operation: Operation{ID: "op_00000000000000000000000000000001", Kind: OpConnect, Status: OpRunning, Step: "connect_tunnel", ProfileID: testProfile, CreatedAt: created}},
		{Operation: Operation{ID: "op_00000000000000000000000000000002", Kind: OpDisconnect, Status: OpQueued, Step: "queued", ProfileID: testProfile, CreatedAt: created}},
		{Operation: Operation{ID: "op_00000000000000000000000000000003", Kind: OpTrustRuntime, Status: OpSucceeded, Step: "trust_runtime", CreatedAt: created}, Provider: "wsl", Target: "Ubuntu"},
	}

	data, err := json.Marshal(operationFile{Version: 1, Operations: ops})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, operationsFile), data, 0o600); err != nil {
		t.Fatal(err)
	}

	engine := &fakeEngine{}
	m := newTestManager(t, dir, engine)
	m.Wait()

	if calls := engine.Calls(); !slices.Equal(calls, []string{"reconcile"}) {
		t.Fatalf("calls %v", calls)
	}

	stored := readStored(t, dir)
	if stored[0].Status != OpInterrupted || stored[1].Status != OpInterrupted || stored[2].Status != OpSucceeded ||
		stored[0].Step != "connect_tunnel" || stored[0].CompletedAt == nil || stored[2].Target != "Ubuntu" {
		t.Fatalf("stored %+v", stored)
	}

	if listed, _ := m.Operations(); listed[0].ID != ops[2].ID {
		t.Fatalf("newest first: %+v", listed)
	}
}

func TestEndpointOperationsAreNeverWritten(t *testing.T) {
	dir := t.TempDir()
	m := newTestManager(t, dir, &fakeEngine{})
	m.Wait()

	start, err := m.Submit(OperationRequest{Kind: OpStartProxy, EndpointID: testEndpoint})
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()

	connect, err := m.Submit(connectRequest)
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()

	failWrites(t)

	stop, err := m.Submit(OperationRequest{Kind: OpStopProxy, EndpointID: testEndpoint})
	if err != nil {
		t.Fatal("an endpoint operation needs no write: ", err)
	}
	m.Wait()

	listed, _ := m.Operations()
	if len(listed) != 3 || listed[0].ID != stop.ID || listed[1].ID != connect.ID || listed[2].ID != start.ID ||
		listed[0].Status != OpSucceeded || listed[2].EndpointID != testEndpoint {
		t.Fatalf("listed %+v", listed)
	}

	data, err := control.ReadStateFile(filepath.Join(dir, operationsFile))
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(data), "endpoint") {
		t.Fatalf("written: %s", data)
	}

	if stored := readStored(t, dir); len(stored) != 1 || stored[0].ID != connect.ID || stored[0].Status != OpSucceeded {
		t.Fatalf("stored %+v", stored)
	}
}

func TestEndpointOperationsKeepTheWrittenHistory(t *testing.T) {
	dir := t.TempDir()

	store, _, err := openOperationStore(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	id := func(n int) string { return fmt.Sprintf("op_%032x", n) }
	put := func(n int, endpoint string) {
		if err := store.put(storedOperation{Operation: Operation{ID: id(n), Kind: OpConnect, EndpointID: endpoint}}); err != nil {
			t.Fatal(err)
		}
	}

	put(1, "")
	for n := 2; n < 2+keptOperations+20; n++ {
		put(n, testEndpoint)
	}
	put(500, "")

	if stored := readStored(t, dir); len(stored) != 2 || stored[0].ID != id(1) || stored[1].ID != id(500) {
		t.Fatalf("written %+v", stored)
	}

	listed := store.list()
	if len(listed) != keptOperations+2 || listed[0].ID != id(500) || listed[len(listed)-1].ID != id(1) ||
		listed[len(listed)-2].ID != id(22) {
		t.Fatalf("listed %d, newest %s, oldest %s", len(listed), listed[0].ID, listed[len(listed)-1].ID)
	}
}

func TestOneOperationAtATime(t *testing.T) {
	blocked, release := blocker()
	engine := &fakeEngine{connect: func(ctx context.Context, step Step) (string, error) {
		<-blocked
		return "", nil
	}}

	m := newTestManager(t, t.TempDir(), engine, release)

	if _, err := m.Submit(connectRequest); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Submit(OperationRequest{Kind: OpDisconnect, ProfileID: testProfile}); labruntime.ErrorCode(err) != CodeOperationActive {
		t.Fatalf("second submit: %v", err)
	}

	release()
	m.Wait()

	if _, err := m.Submit(OperationRequest{Kind: OpDisconnect, ProfileID: testProfile}); err != nil {
		t.Fatalf("after the first: %v", err)
	}
}

// A clean start reconciles in the background and admits meanwhile; the admitted operation runs
// after the reconcile and stays the only one.
func TestStartupReconcileKeepsOneOperationAtATime(t *testing.T) {
	reconciling, endReconcile := blocker()
	connecting, endConnect := blocker()

	engine := &fakeEngine{
		reconcile: func() { <-reconciling },
		connect: func(ctx context.Context, step Step) (string, error) {
			<-connecting
			return "", nil
		},
	}

	m := newTestManager(t, t.TempDir(), engine, endReconcile, endConnect)
	waitFor(t, "the startup reconcile", func() bool { return slices.Contains(engine.Calls(), "reconcile") })

	if _, err := m.Submit(connectRequest); err != nil {
		t.Fatalf("submit during the startup reconcile: %v", err)
	}

	if slices.Contains(engine.Calls(), "connect") {
		t.Fatal("ran alongside the reconcile")
	}

	endReconcile()
	waitFor(t, "the connect", func() bool { return slices.Contains(engine.Calls(), "connect") })

	if _, err := m.Submit(OperationRequest{Kind: OpDisconnect, ProfileID: testProfile}); labruntime.ErrorCode(err) != CodeOperationActive {
		t.Fatalf("second submit: %v", err)
	}
}

// With the gate held, its round would be skipped.
func TestObserverKickedWithTheGateFree(t *testing.T) {
	gate := &sync.Mutex{}
	free := make(chan bool, 4)

	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, func() {
		ok := gate.TryLock()
		if ok {
			gate.Unlock()
		}
		free <- ok
	})
	t.Cleanup(m.Wait)

	if !<-free {
		t.Fatal("startup reconcile kicked with the gate held")
	}

	if _, err := m.Submit(connectRequest); err != nil {
		t.Fatal(err)
	}

	if !<-free {
		t.Fatal("operation kicked with the gate held")
	}
}

func TestRefreshRoutesKeepsTheReconcile(t *testing.T) {
	engine := &fakeEngine{}
	m := newTestManager(t, t.TempDir(), engine)
	m.Wait()

	m.RefreshRoutes(context.Background(), RuntimeSnapshot{Runtimes: []RuntimeObservation{
		{ID: "runtime_a", Status: "online"},
		{ID: "runtime_b", Status: "unreachable"},
		{ID: "runtime_c", Status: "untrusted"},
		{ID: "runtime_d", Status: "unknown"},
		{ID: "runtime_e", Status: "incompatible"},
	}})

	if calls := engine.Calls(); !slices.Equal(calls, []string{"reconcile", "refresh"}) {
		t.Fatalf("calls %v", calls)
	}

	want := map[string]string{"runtime_b": labruntime.CodeRuntimeUnavailable, "runtime_c": labruntime.CodeRuntimeUntrusted,
		"runtime_d": labruntime.CodeRuntimeUnavailable, "runtime_e": CodeHelperIncompatible}
	if !maps.Equal(engine.down, want) {
		t.Fatalf("down %v", engine.down)
	}
}

func TestRefreshRoutesSkipsAFreshRead(t *testing.T) {
	now := time.Now()
	engine := &fakeEngine{snapshot: Snapshot{ObservedAt: &now}}
	m := newTestManager(t, t.TempDir(), engine)
	m.Wait()

	m.RefreshRoutes(context.Background(), RuntimeSnapshot{})
	if calls := engine.Calls(); !slices.Equal(calls, []string{"reconcile"}) {
		t.Fatalf("fresh: calls %v", calls)
	}

	earlier := now.Add(-freshRoutes)
	m.mu.Lock()
	m.snapshot.ObservedAt = &earlier
	m.mu.Unlock()

	m.RefreshRoutes(context.Background(), RuntimeSnapshot{})
	if calls := engine.Calls(); !slices.Equal(calls, []string{"reconcile", "refresh"}) {
		t.Fatalf("stale: calls %v", calls)
	}
}

// A recovery the controller ran on its own changed routes the last reconcile read.
func TestRefreshRoutesReadsAfterATrackedOperation(t *testing.T) {
	now := time.Now()
	engine := &fakeEngine{snapshot: Snapshot{ObservedAt: &now}}
	m := newTestManager(t, t.TempDir(), engine)
	m.Wait()

	m.track(OpRecoverProfile, testProfile).finish(context.Background(), nil)

	m.RefreshRoutes(context.Background(), RuntimeSnapshot{})
	if calls := engine.Calls(); !slices.Equal(calls, []string{"reconcile", "refresh"}) {
		t.Fatalf("calls %v", calls)
	}
}

// A fresh read is skipped only when it read everything and the round found every runtime online.
func TestRefreshRoutesReadsAgainAfterAProblem(t *testing.T) {
	now := time.Now()
	later := now.Add(10 * time.Minute)
	online := RuntimeSnapshot{Runtimes: []RuntimeObservation{{ID: "runtime_a", Status: "online"}}}

	cases := map[string]struct {
		last     Snapshot
		runtimes RuntimeSnapshot
	}{
		"journal unread":     {Snapshot{ObservedAt: &now, JournalErrorCode: "RESERVATION_JOURNAL_BUSY"}, online},
		"state unread":       {Snapshot{ObservedAt: &now, ErrorCode: "RUNTIME_STATE_UNAVAILABLE"}, online},
		"helper unread":      {Snapshot{ObservedAt: &now, Routes: []ProfileRoute{{ErrorCode: CodeHelperIncompatible}}}, online},
		"runtime found down": {Snapshot{ObservedAt: &now}, RuntimeSnapshot{Runtimes: []RuntimeObservation{{ID: "runtime_a", Status: "untrusted"}}}},
		"runtimes unread":    {Snapshot{ObservedAt: &now}, RuntimeSnapshot{ErrorCode: "RUNTIME_STATE_UNAVAILABLE"}},
		"clock stepped back": {Snapshot{ObservedAt: &later}, online},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			engine := &fakeEngine{snapshot: c.last}
			m := newTestManager(t, t.TempDir(), engine)
			m.Wait()

			m.RefreshRoutes(context.Background(), c.runtimes)
			if calls := engine.Calls(); !slices.Equal(calls, []string{"reconcile", "refresh"}) {
				t.Fatalf("calls %v", calls)
			}
		})
	}
}

func TestStartupAfterAnInterruptionAdmitsNothingUntilReconciled(t *testing.T) {
	dir := t.TempDir()
	op := storedOperation{Operation: Operation{ID: "op_00000000000000000000000000000001", Kind: OpConnect, Status: OpRunning,
		Step: "create_lab", ProfileID: testProfile, CreatedAt: time.Unix(100, 0).UTC()}}

	data, err := json.Marshal(operationFile{Version: 1, Operations: []storedOperation{op}})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, operationsFile), data, 0o600); err != nil {
		t.Fatal(err)
	}

	reconciling, endReconcile := blocker()
	engine := &fakeEngine{reconcile: func() { <-reconciling }}

	m := newTestManager(t, dir, engine, endReconcile)
	waitFor(t, "the startup reconcile", func() bool { return slices.Contains(engine.Calls(), "reconcile") })

	if _, err := m.Submit(connectRequest); labruntime.ErrorCode(err) != CodeOperationActive {
		t.Fatalf("submit during the reconcile: %v", err)
	}

	endReconcile()
	m.Wait()

	if _, err := m.Submit(connectRequest); err != nil {
		t.Fatalf("submit after the reconcile: %v", err)
	}
}

func TestStepIsOnDiskBeforeTheMutation(t *testing.T) {
	dir := t.TempDir()

	var seen storedOperation

	engine := &fakeEngine{connect: func(ctx context.Context, step Step) (string, error) {
		if err := step("create_lab", true); err != nil {
			return "", err
		}
		seen = readStored(t, dir)[0]
		return "wgstage_00000000000000000000000000000001", nil
	}}

	m := newTestManager(t, dir, engine)

	op, err := m.Submit(connectRequest)
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()

	if seen.Step != "create_lab" || seen.Status != OpRunning || seen.StartedAt == nil {
		t.Fatalf("on disk at the mutation: %+v", seen)
	}

	if got, _, _ := m.Operation(op.ID); got.StageID != "wgstage_00000000000000000000000000000001" || got.Step != "create_lab" {
		t.Fatalf("finished: %+v", got)
	}
}

func TestOutcomes(t *testing.T) {
	unconfirmed := labruntime.Errorf(labops.CodeReservationReleaseUnconfirmed, "x")

	cases := []struct {
		name     string
		mutating bool
		err      error
		status   OperationStatus
		code     string
	}{
		{"success", true, nil, OpSucceeded, ""},
		{"killed helperctl", true, labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "x"), OpUncertain, labruntime.CodeRuntimeUnavailable},
		{"uncoded", true, errors.New("x"), OpUncertain, labruntime.CodeInternal},
		{"state uncertain", true, labruntime.Errorf(labruntime.CodeStateUncertain, "x"), OpUncertain, labruntime.CodeStateUncertain},
		{"release unconfirmed", true, unconfirmed, OpUncertain, labops.CodeReservationReleaseUnconfirmed},
		{"deadline", true, context.DeadlineExceeded, OpUncertain, labruntime.CodeInternal},
		{"busy refusal", true, labruntime.Errorf(labruntime.CodeLabBusy, "x"), OpFailed, labruntime.CodeLabBusy},
		{"held", true, labruntime.Errorf(labops.CodeReservationHeld, "x"), OpFailed, labops.CodeReservationHeld},
		{"read", false, labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "x"), OpFailed, labruntime.CodeRuntimeUnavailable},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			engine := &fakeEngine{connect: func(ctx context.Context, step Step) (string, error) {
				if err := step("x", c.mutating); err != nil {
					return "", err
				}
				return "", c.err
			}}

			m := newTestManager(t, t.TempDir(), engine)

			op, err := m.Submit(connectRequest)
			if err != nil {
				t.Fatal(err)
			}
			m.Wait()

			if got, _, _ := m.Operation(op.ID); got.Status != c.status || got.ErrorCode != c.code {
				t.Fatalf("got %s %q", got.Status, got.ErrorCode)
			}
		})
	}
}

// An unrecorded step never runs; the mutating one before it leaves the outcome uncertain.
func TestUnrecordedStepStopsBeforeItRuns(t *testing.T) {
	dir := t.TempDir()
	ran := false

	engine := &fakeEngine{connect: func(ctx context.Context, step Step) (string, error) {
		if err := step("create_lab", true); err != nil {
			return "", err
		}

		failWrites(t)

		if err := step("connect_tunnel", true); err != nil {
			return "", err
		}

		ran = true
		return "", nil
	}}

	m := newTestManager(t, dir, engine)

	op, err := m.Submit(connectRequest)
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()

	got, _, _ := m.Operation(op.ID)
	if ran || got.Status != OpUncertain || got.ErrorCode != labruntime.CodeStateUncertain || got.Step != "connect_tunnel" {
		t.Fatalf("ran %v, got %+v", ran, got)
	}
}

func TestLostRecordKeepsTheOutcome(t *testing.T) {
	dir := t.TempDir()

	engine := &fakeEngine{connect: func(ctx context.Context, step Step) (string, error) {
		if err := step("reserve_ip", true); err != nil {
			return "", err
		}

		failWrites(t)

		return "", nil
	}}

	m := newTestManager(t, dir, engine)

	op, err := m.Submit(connectRequest)
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()

	if got, _, _ := m.Operation(op.ID); got.Status != OpSucceeded {
		t.Fatalf("got %+v", got)
	}
}

func TestUnbindRunsTheEngine(t *testing.T) {
	engine := &fakeEngine{}
	m := NewManager(t.TempDir(), engine, &sync.Mutex{}, time.Now, nil)
	m.Wait()

	op, err := m.Submit(OperationRequest{Kind: OpUnbind, ProfileID: testProfile})
	if err != nil {
		t.Fatal(err)
	}

	m.Wait()

	done, ok, err := m.Operation(op.ID)
	if err != nil || !ok || done.Status != OpSucceeded || done.Step != "unbind" || !slices.Contains(engine.Calls(), "unbind") {
		t.Fatalf("operation %+v %v, calls %v", done, err, engine.Calls())
	}
}

func TestUntrustRunsTheEngine(t *testing.T) {
	engine := &fakeEngine{}
	m := NewManager(t.TempDir(), engine, &sync.Mutex{}, time.Now, nil)
	m.Wait()

	const runtime = "runtime_00000000000000000000000000000003"

	op, err := m.Submit(OperationRequest{Kind: OpUntrust, RuntimeID: runtime})
	if err != nil {
		t.Fatal(err)
	}

	m.Wait()

	done, ok, err := m.Operation(op.ID)
	if err != nil || !ok || done.Status != OpSucceeded || done.RuntimeID != runtime ||
		!slices.Contains(engine.Calls(), "untrust "+runtime) {
		t.Fatalf("operation %+v %v, calls %v", done, err, engine.Calls())
	}
}

func TestRequestShapes(t *testing.T) {
	stage := "wgstage_00000000000000000000000000000001"
	runtime := "runtime_00000000000000000000000000000001"

	valid := []OperationRequest{
		{Kind: OpTrustRuntime, Provider: "wsl", Target: "Ubuntu"},
		{Kind: OpConnect, ProfileID: testProfile, RuntimeID: runtime},
		{Kind: OpConnect, ProfileID: testProfile, RuntimeID: runtime, StageID: stage},
		{Kind: OpDisconnect, ProfileID: testProfile},
		{Kind: OpUnbind, ProfileID: testProfile},
		{Kind: OpUntrust, RuntimeID: runtime},
		{Kind: OpDeleteProfile, ProfileID: testProfile},
		{Kind: OpRotateCredentials, EndpointID: testEndpoint},
		{Kind: OpStartProxy, EndpointID: testEndpoint},
		{Kind: OpStopProxy, EndpointID: testEndpoint},
		{Kind: OpImportConfig, ProfileID: testProfile, RuntimeID: runtime, Config: []byte("[Interface]\n")},
		{Kind: OpStartProfile, ProfileID: testProfile},
		{Kind: OpStopProfile, ProfileID: testProfile},
		{Kind: OpCheckConnection, EndpointID: testEndpoint, CheckURL: "https://check.test/ip?format=text"},
	}

	invalid := []OperationRequest{
		{Kind: "delete_lab", ProfileID: testProfile},
		{Kind: OpTrustRuntime},
		{Kind: OpTrustRuntime, Provider: "wsl", Target: "Ubuntu", ProfileID: testProfile},
		{Kind: OpConnect, ProfileID: testProfile},
		{Kind: OpConnect, ProfileID: "../x", RuntimeID: runtime},
		{Kind: OpConnect, ProfileID: testProfile, RuntimeID: runtime, StageID: "-x"},
		{Kind: OpConnect, ProfileID: testProfile, RuntimeID: runtime, Provider: "wsl"},
		{Kind: OpDisconnect, ProfileID: testProfile, RuntimeID: runtime},
		{Kind: OpDisconnect, ProfileID: testProfile, Target: "x"},
		{Kind: OpUnbind},
		{Kind: OpUnbind, ProfileID: testProfile, RuntimeID: runtime},
		{Kind: OpDeleteProfile},
		{Kind: OpDeleteProfile, ProfileID: "../x"},
		{Kind: OpDeleteProfile, ProfileID: testProfile, RuntimeID: runtime},
		{Kind: OpDeleteProfile, ProfileID: testProfile, EndpointID: testEndpoint},
		{Kind: OpRotateCredentials},
		{Kind: OpRotateCredentials, EndpointID: testEndpoint, ProfileID: testProfile},
		{Kind: OpStartProfile},
		{Kind: OpStartProfile, ProfileID: testProfile, EndpointID: testEndpoint},
		{Kind: OpStopProfile, ProfileID: testProfile, RuntimeID: runtime},
		{Kind: OpStartProxy, EndpointID: testEndpoint, CheckURL: "https://check.test/"},
		{Kind: OpCheckConnection, EndpointID: testEndpoint},
		{Kind: OpCheckConnection, CheckURL: "https://check.test/"},
		{Kind: OpCheckConnection, EndpointID: testEndpoint, ProfileID: testProfile, CheckURL: "https://check.test/"},
		{Kind: OpCheckConnection, EndpointID: testEndpoint, CheckURL: "http://check.test/"},
		{Kind: OpCheckConnection, EndpointID: testEndpoint, CheckURL: "https://user:pass@check.test/"},
		{Kind: OpCheckConnection, EndpointID: testEndpoint, CheckURL: "https:///ip"},
		{Kind: OpCheckConnection, EndpointID: testEndpoint, CheckURL: "https://check.test/#x"},
		{Kind: OpCheckConnection, EndpointID: testEndpoint, CheckURL: "https://check.test/" + strings.Repeat("a", maxCheckURL)},
		{Kind: OpUntrust},
		{Kind: OpUntrust, RuntimeID: "wsl"},
		{Kind: OpUntrust, RuntimeID: runtime, ProfileID: testProfile},
		{Kind: OpUntrust, RuntimeID: runtime, Provider: "wsl"},
		{Kind: OpUntrust, RuntimeID: runtime, Target: "Ubuntu"},
		{Kind: OpUntrust, RuntimeID: runtime, StageID: stage},
		{Kind: OpUntrust, RuntimeID: runtime, EndpointID: testEndpoint},
		{Kind: OpUntrust, RuntimeID: runtime, Config: []byte("[Interface]\n")},
		{Kind: OpStartProxy},
		{Kind: OpStartProxy, EndpointID: "proxy_x"},
		{Kind: OpStartProxy, EndpointID: testEndpoint, ProfileID: testProfile},
		{Kind: OpStopProxy, EndpointID: testEndpoint, RuntimeID: runtime},
		{Kind: OpDisconnect, ProfileID: testProfile, EndpointID: testEndpoint},
		{Kind: OpConnect, ProfileID: testProfile, RuntimeID: runtime, EndpointID: testEndpoint},
		{Kind: OpConnect, ProfileID: testProfile, RuntimeID: runtime, Config: []byte("[Interface]\n")},
		{Kind: OpDisconnect, ProfileID: testProfile, Config: []byte("[Interface]\n")},
		{Kind: OpImportConfig, ProfileID: testProfile, RuntimeID: runtime},
		{Kind: OpImportConfig, ProfileID: testProfile, Config: []byte("[Interface]\n")},
		{Kind: OpImportConfig, ProfileID: testProfile, RuntimeID: "wsl", Config: []byte("[Interface]\n")},
		{Kind: OpImportConfig, RuntimeID: runtime, Config: []byte("[Interface]\n")},
		{Kind: OpImportConfig, ProfileID: testProfile, RuntimeID: runtime, StageID: stage, Config: []byte("[Interface]\n")},
		{Kind: OpImportConfig, ProfileID: testProfile, RuntimeID: runtime, Config: bytes.Repeat([]byte{'a'}, control.MaxWireGuardConfigBytes+1)},
	}

	for _, r := range valid {
		if err := r.validate(); err != nil {
			t.Errorf("%+v refused: %v", r, err)
		}
	}

	for _, r := range invalid {
		if err := r.validate(); err == nil {
			t.Errorf("%+v accepted", r)
		}
	}
}

func TestImportConfigIsNeverWritten(t *testing.T) {
	dir := t.TempDir()
	secret := "[Interface]\nPrivateKey = c2VjcmV0LWtleS1tYXRlcmlhbC1uZXZlci1lY2hvZWQ=\n"
	config := []byte(secret)

	var seen string
	var onDisk []byte

	engine := &fakeEngine{stage: func(config []byte, step Step) (string, error) {
		seen = string(config)

		if err := step("stage_config", true); err != nil {
			return "", err
		}

		data, err := os.ReadFile(filepath.Join(dir, operationsFile))
		if err != nil {
			return "", err
		}
		onDisk = data

		return "wgstage_00000000000000000000000000000001", nil
	}}

	m := newTestManager(t, dir, engine)
	m.Wait()

	op, err := m.Submit(OperationRequest{Kind: OpImportConfig, ProfileID: testProfile,
		RuntimeID: "runtime_00000000000000000000000000000001", Config: config})
	if err != nil {
		t.Fatal(err)
	}

	m.Wait()

	got, _, _ := m.Operation(op.ID)
	if got.Status != OpSucceeded || got.StageID != "wgstage_00000000000000000000000000000001" || seen != secret {
		t.Fatalf("import: %+v (engine saw the config: %v)", got, seen == secret)
	}

	final, err := os.ReadFile(filepath.Join(dir, operationsFile))
	if err != nil {
		t.Fatal(err)
	}

	encoded := base64.StdEncoding.EncodeToString([]byte(secret))

	for _, data := range [][]byte{onDisk, final} {
		if len(data) == 0 || bytes.Contains(data, []byte("PrivateKey")) || bytes.Contains(data, []byte(encoded[:16])) ||
			bytes.Contains(data, []byte(`"config"`)) {
			t.Fatalf("the config reached the operation record: %s", data)
		}
	}

	if !bytes.Equal(config, make([]byte, len(config))) {
		t.Fatal("the config was kept after the operation")
	}

	raw, err := json.Marshal(got)
	if err != nil || bytes.Contains(raw, []byte(`"config"`)) || bytes.Contains(raw, []byte("PrivateKey")) {
		t.Fatalf("the operation reply names a config: %s", raw)
	}
}

func TestImportConfigOutcomes(t *testing.T) {
	for code, want := range map[string]OperationStatus{
		labruntime.CodeConfigInvalid:      OpFailed,
		labruntime.CodeLabExists:          OpFailed,
		labruntime.CodeRuntimeUnavailable: OpUncertain,
	} {
		engine := &fakeEngine{stage: func(config []byte, step Step) (string, error) {
			if err := step("stage_config", true); err != nil {
				return "", err
			}
			return "", labruntime.Errorf(code, "refused")
		}}

		m := newTestManager(t, t.TempDir(), engine)
		m.Wait()

		op, err := m.Submit(OperationRequest{Kind: OpImportConfig, ProfileID: testProfile,
			RuntimeID: "runtime_00000000000000000000000000000001", Config: []byte("[Interface]\n")})
		if err != nil {
			t.Fatal(err)
		}

		m.Wait()

		if got, _, _ := m.Operation(op.ID); got.Status != want || got.ErrorCode != code || got.Step != "stage_config" {
			t.Errorf("%s: %+v", code, got)
		}
	}
}

func TestOperationIsTerminalOnlyAfterReconciliation(t *testing.T) {
	engine := &fakeEngine{}
	m := NewManager(t.TempDir(), engine, &sync.Mutex{}, time.Now, nil)
	m.Wait()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	engine.reconcile = func() {
		close(entered)
		<-release
	}
	request := OperationRequest{Kind: OpConnect, ProfileID: testProfile, RuntimeID: testRuntime}
	op, err := m.Submit(request)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("reconciliation did not start")
	}
	running, _, err := m.Operation(op.ID)
	if err != nil || running.Status != OpRunning {
		t.Fatalf("operation became terminal during reconciliation: %+v (%v)", running, err)
	}
	if _, err := m.Submit(request); !errors.Is(err, errOperationActive) {
		t.Fatalf("admitted another operation during reconciliation: %v", err)
	}
	unblock()
	m.Wait()
	done, _, err := m.Operation(op.ID)
	if err != nil || done.Status != OpSucceeded {
		t.Fatalf("operation did not succeed: %+v (%v)", done, err)
	}
	engine.reconcile = nil
	if _, err := m.Submit(request); err != nil {
		t.Fatalf("could not submit after success: %v", err)
	}
	m.Wait()
}
