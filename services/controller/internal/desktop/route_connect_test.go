package desktop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

type fakeMonitoredOps struct {
	*fakeOps
	report  control.RouteValidationReport
	timings *labops.MonitoredConnectTimings
}

type monitoredCheckpointEngine struct{ *fakeEngine }

func (e monitoredCheckpointEngine) ConnectMonitoredRoute(_ context.Context, _, _ string, step Step) error {
	if err := step("reserve_ip", true); err != nil {
		return err
	}
	// Fault only the checkpoint after the helper has prepared the lease.
	failing.Store(true)
	defer failing.Store(false)
	return step("route_monitored", false)
}

func (f fakeMonitoredOps) ConnectMonitoredRoute(profileID, runtimeID string, timings labops.MonitoredConnectTimings,
	step func(string, bool) error) (control.RouteValidationReport, error) {
	if f.timings != nil {
		*f.timings = timings
	}
	if err := f.call("ConnectMonitoredRoute " + profileID + " " + runtimeID); err != nil {
		return control.RouteValidationReport{}, err
	}
	return f.report, step("reserve_ip", true)
}

func monitoredRouteFixture(t *testing.T) *engineFixture {
	t.Helper()
	f := readyRouteFixture(t)
	setFixtureDoubleHop(t, f)
	f.ops.helperAhead = control.LabRouteMonitorInterface - control.LabHelperInterface
	f.ops.labs[0].Topology = control.TopologyDoubleHop
	f.ops.leases[0].Topology = control.TopologyDoubleHop
	return f
}

func setFixtureDoubleHop(t *testing.T, f *engineFixture) {
	t.Helper()
	editState(t, f, func(state map[string]any) {
		state["version"] = 2
		state["profiles"].([]any)[0].(map[string]any)["route"] = map[string]any{
			"topology": control.TopologyDoubleHop, "transport": control.TransportDirect,
		}
	})
}

func TestConnectMonitoredRouteOperation(t *testing.T) {
	f := monitoredRouteFixture(t)
	if _, err := control.UpdateRuntimeState(f.dataDir, func(state *control.RuntimeState) error {
		state.RemoveBinding(f.profileID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var timings labops.MonitoredConnectTimings
	ops := fakeMonitoredOps{fakeOps: f.ops, timings: &timings, report: control.RouteValidationReport{
		Reservation: f.hold(testNamespace),
		Prepared: control.LabPreparedLeaseInfo{LabCandidateInfo: control.LabCandidateInfo{
			LabMultiProbeTarget: control.LabMultiProbeTarget{
				ProfileID: f.profileID, Namespace: testNamespace, TunnelGeneration: testGeneration,
				Topology:            control.TopologyDoubleHop,
				LabMultiProbePolicy: control.LabMultiProbePolicy{RuntimeID: testRuntime, HelperID: testHelper},
			},
		}, ReservationID: testHold},
	}}
	f.engine.open = func(context.Context, labruntime.RuntimeProvider) labOps { return ops }
	m := newTestManager(t, f.dataDir, f.engine)
	request := OperationRequest{Kind: OpConnectMonitoredRoute, ProfileID: f.profileID, RuntimeID: testRuntime}
	bad := request
	bad.StageID = testStage
	if _, err := m.Submit(bad); err == nil {
		t.Fatal("monitored connect accepted a stage in the request")
	}
	single := request
	single.Kind = OpConnect
	if _, err := m.Submit(single); code(err) != labops.CodeRouteUnsupported {
		t.Fatalf("single-hop connect accepted Double-hop: %v", err)
	}
	accepted, err := m.Submit(request)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "monitored connect operation", func() bool {
		op, found, err := m.Operation(accepted.ID)
		return err == nil && found && !op.active()
	})
	m.Wait()
	op, _, err := m.Operation(accepted.ID)
	if err != nil || op.Status != OpSucceeded || op.Step != "route_monitored" || op.RuntimeID != testRuntime || op.StageID != "" {
		t.Fatalf("operation: %+v, %v", op, err)
	}
	count := 0
	for _, call := range f.ops.calls {
		if call == "ConnectMonitoredRoute "+f.profileID+" "+testRuntime {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("monitored connect calls: %v", f.ops.calls)
	}
	if want := labops.DefaultMonitoredConnectTimings(); timings != want || timings.Step >= labops.OpBound ||
		timings.Probe <= timings.Step || timings.Limit <= 0 || timings.Attempts < 2 {
		t.Fatalf("monitored connect bounds %+v, want %+v", timings, want)
	}
}

func TestConnectMonitoredRouteLostCheckpoint(t *testing.T) {
	m := newTestManager(t, t.TempDir(), monitoredCheckpointEngine{&fakeEngine{}})
	request := OperationRequest{Kind: OpConnectMonitoredRoute, ProfileID: testProfile, RuntimeID: testRuntime}
	accepted, err := m.Submit(request)
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	op, _, err := m.Operation(accepted.ID)
	if err != nil || op.Status != OpUncertain || op.ErrorCode != labruntime.CodeStateUncertain {
		t.Fatalf("route checkpoint: %+v, %v", op, err)
	}
}

func TestConnectMonitoredRouteRestart(t *testing.T) {
	dir := t.TempDir()
	id := "op_00000000000000000000000000000001"
	data, err := json.Marshal(operationFile{Version: 1, Operations: []storedOperation{
		{Operation: Operation{ID: id, Kind: OpConnectMonitoredRoute, Status: OpRunning, ProfileID: testProfile,
			RuntimeID: testRuntime, Step: "reserve_ip", CreatedAt: time.Now().UTC()}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, operationsFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	engine := &fakeEngine{}
	m := newTestManager(t, dir, engine)
	m.Wait()
	op, found, err := m.Operation(id)
	if err != nil || !found || op.Status != OpInterrupted || op.Step != "reserve_ip" ||
		!slices.Equal(engine.Calls(), []string{"reconcile"}) {
		t.Fatalf("restart: %+v, %v, calls %v", op, err, engine.Calls())
	}
}

func TestMonitoredRouteSnapshot(t *testing.T) {
	f := monitoredRouteFixture(t)
	snapshot := f.engine.Reconcile(t.Context())
	tunnel := snapshot.View().Tunnels[0]
	if !tunnel.MonitorOnly || tunnel.State != RouteAttention || tunnel.VerifiedTopology != "" {
		t.Fatalf("monitored route: %+v", tunnel)
	}
	for _, tt := range []struct {
		name string
		edit func(*Snapshot)
	}{
		{"faulted lab", func(s *Snapshot) { s.Routes[0].LabState = control.LabFaulted }},
		{"unhealthy monitor", func(s *Snapshot) { s.Routes[0].MonitorHealthy = false }},
		{"unknown generation", func(s *Snapshot) { s.Routes[0].Generation = "" }},
		{"different generation", func(s *Snapshot) { s.Routes[0].Generation = "tunnelgen_ffffffffffffffffffffffffffffffff" }},
		{"missing reservation", func(s *Snapshot) { s.Routes[0].ReservationID = "" }},
		{"ownership mismatch", func(s *Snapshot) { s.Routes[0].recordedEpoch = "" }},
		{"different topology", func(s *Snapshot) { *s = s.against(map[string]string{f.profileID: control.TopologySingleHop}) }},
		{"no current profile", func(s *Snapshot) { *s = s.against(nil) }},
		{"journal error", func(s *Snapshot) { s.JournalErrorCode = CodeReservationKeyMissing }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			other := snapshot
			other.Routes = slices.Clone(snapshot.Routes)
			tt.edit(&other)
			if tunnel := other.View().Tunnels[0]; tunnel.MonitorOnly || tunnel.State == RouteReady {
				t.Fatalf("invalid monitored status: %+v", tunnel)
			}
		})
	}
	f.ops.labs[0].State = control.LabFaulted
	if route := f.engine.Reconcile(t.Context()).View().Tunnels[0]; route.MonitorOnly || route.State != RouteAttention {
		t.Fatalf("faulted observation: %+v", route)
	}
}

func TestDoubleHopEndpointInterface5Refusal(t *testing.T) {
	f := newListenFixtureForTopology(t, true)
	f.rt.update(func(r *listenRuntime) { r.info.Interface = control.LabRouteMonitorInterface })
	for _, request := range []OperationRequest{
		{Kind: OpStartProfile, ProfileID: f.profileID},
		{Kind: OpStartProxy, EndpointID: f.endpointID},
	} {
		if runtime, err := f.engine.Admit(request); err != nil || runtime != testRuntime {
			t.Fatalf("admit %s: %v", request.Kind, err)
		}
	}
	if err := f.start(); code(err) != labruntime.CodeOperationDisabled ||
		!slices.Equal(f.steps, []string{"check_endpoint"}) || f.engine.endpoints.active(f.endpointID) || portListening(f.port) {
		t.Fatalf("start: %v, steps %v", err, f.steps)
	}
	f.requireHold(t)
}

func TestMonitoredRouteDisconnect(t *testing.T) {
	f := monitoredRouteFixture(t)
	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}, nil}
	f.ops.release.RevokedLease.GenerationRetired = true
	if err := f.disconnect(); err != nil {
		t.Fatal(err)
	}
	want := []string{"ListReservations", "ReleaseEgress", "ListReservations", "CurrentRuntime", "ListLabs", "ListReservations", "DeleteLab"}
	if !slices.Equal(f.ops.calls, want) {
		t.Fatalf("disconnect calls: %v, want %v", f.ops.calls, want)
	}
}
