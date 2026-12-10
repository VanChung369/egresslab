package desktop

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func TestStartAndStopEveryEndpointOfAProfile(t *testing.T) {
	f := newEngineFixture(t, testNamespace)
	f.engine.stopWait = time.Second

	if _, err := f.store.CreateEndpoint("Second", "http-connect", f.profileID, 1081); err != nil {
		t.Fatal(err)
	}

	ids := []string{}
	for _, endpoint := range f.store.Endpoints() {
		ids = append(ids, endpoint.ID)
	}
	slices.Sort(ids)

	listened := []string{}
	refuse := ""

	f.engine.listen = func(ctx context.Context, endpointID string, step Step) (endpointListener, error) {
		if endpointID == refuse {
			return nil, labruntime.Errorf(labruntime.CodeLabFaulted, "faulted")
		}

		listened = append(listened, endpointID)

		return &fakeListener{reservationID: testHold, ended: make(chan error, 1)}, step("listen", false)
	}

	t.Cleanup(func() {
		for _, id := range ids {
			_ = f.engine.endpoints.stopAll([]string{id}, time.Second)
		}
	})

	start := OperationRequest{Kind: OpStartProfile, ProfileID: f.profileID}

	if runtime, err := f.engine.Admit(start); err != nil || runtime != testRuntime {
		t.Fatalf("admit: %q %v", runtime, err)
	}

	refuse = ids[1]

	if err := f.engine.StartProfileEndpoints(context.Background(), f.profileID, f.step); code(err) != labruntime.CodeLabFaulted {
		t.Fatalf("a failed endpoint: %v", err)
	}

	if !f.engine.endpoints.active(ids[0]) || f.engine.endpoints.active(ids[1]) {
		t.Fatal("the endpoint started before the failure was stopped, or the failed one is served")
	}

	refuse = ""

	if err := f.engine.StartProfileEndpoints(context.Background(), f.profileID, f.step); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(listened, ids) {
		t.Fatalf("listened %v, want each once, in order %v", listened, ids)
	}

	if _, err := f.engine.Admit(start); code(err) != CodeEndpointNotFound {
		t.Fatalf("admitted with every endpoint served: %v", err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpStartProfile, ProfileID: "profile_0123456789abcdef"}); code(err) != CodeProfileNotFound {
		t.Fatalf("unknown profile: %v", err)
	}

	f.steps = nil

	if err := f.engine.StopProfileEndpoints(context.Background(), f.profileID, f.step); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(f.steps, []string{"check_profile", "stop_listener!", "stopped"}) {
		t.Fatalf("every listener is stopped in one step: %v", f.steps)
	}

	for _, id := range ids {
		if f.engine.endpoints.active(id) {
			t.Fatalf("%s still served", id)
		}
	}

	for _, call := range []string{"ReleaseEgress", "DeleteLab", "UnbindProfile"} {
		if f.ops.count(call) != 0 {
			t.Fatalf("stopping a profile's endpoints changed its route: %v", f.ops.calls)
		}
	}

	if err := f.engine.StopProfileEndpoints(context.Background(), f.profileID, f.step); err != nil {
		t.Fatalf("nothing to stop: %v", err)
	}
}

func TestStartEveryEndpointNeedsABinding(t *testing.T) {
	f := newEngineFixture(t, testNamespace)

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		s.RemoveBinding(f.profileID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpStartProfile, ProfileID: f.profileID}); code(err) != CodeProfileNotBound {
		t.Fatalf("unbound: %v", err)
	}
}

func TestListenerOperationsStayInMemory(t *testing.T) {
	dir := t.TempDir()
	m := newTestManager(t, dir, &fakeEngine{})
	m.Wait()

	for _, r := range []OperationRequest{
		{Kind: OpStartProfile, ProfileID: testProfile},
		{Kind: OpStopProfile, ProfileID: testProfile},
		{Kind: OpCheckConnection, EndpointID: testEndpoint, CheckURL: "https://check.test/ip"},
		{Kind: OpDisconnect, ProfileID: testProfile},
	} {
		op, err := m.Submit(r)
		if err != nil {
			t.Fatal(err)
		}
		m.Wait()

		done, ok, _ := m.Operation(op.ID)
		if !ok || done.Status != OpSucceeded {
			t.Fatalf("%s: %+v", r.Kind, done)
		}

		if r.Kind == OpCheckConnection && done.EgressIP != "192.0.2.1" {
			t.Fatalf("check: %+v", done)
		}
	}

	stored := readStored(t, dir)
	if len(stored) != 1 || stored[0].Kind != OpDisconnect {
		t.Fatalf("written: %+v", stored)
	}

}
