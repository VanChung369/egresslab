package desktop

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func enableTestRouteRecovery(t *testing.T, f *listenFixture) labops.RecoveryPolicy {
	t.Helper()
	policy := labops.DefaultRecoveryPolicy()
	policy.Enabled = true
	if err := f.engine.policies.set(f.profileID, policy, func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	f.engine.recoveryTimings.Poll = 10 * time.Millisecond
	return policy
}

func TestDoubleHopRecoveryMultipleEndpoints(t *testing.T) {
	f := newListenFixtureForTopology(t, true)
	enableTestRouteRecovery(t, f)
	other := createRouteTestEndpoint(t, f, "Other SOCKS", control.ProxyProtocolSOCKS5, `{"mode":"random"}`)
	if err := f.engine.StartProfileEndpoints(t.Context(), f.profileID, f.step); err != nil {
		t.Fatal(err)
	}
	f.engine.endpoints.mu.Lock()
	p := f.engine.endpoints.profiles[f.profileID]
	old := p.lives[f.endpointID]
	supervisors := len(f.engine.endpoints.supervisors)
	f.engine.endpoints.mu.Unlock()
	if supervisors != 1 || p.approval == nil {
		t.Fatal("endpoints did not share one approved supervisor")
	}
	listenerA := f.itemOf(t, f.endpointID, Snapshot{}).ListenerID
	listenerB := f.itemOf(t, other.ID, Snapshot{}).ListenerID
	credentials := f.credentials(t, f.endpointID)
	addr := loopbackAddr(f.port)
	client, err := socksConnect(addr, credentials, socksDestination)
	if err != nil || client.conn == nil {
		t.Fatalf("open before recovery: %+v %v", client, err)
	}
	defer client.conn.Close()

	entered, release := make(chan struct{}), make(chan struct{})
	letRecoveryProceed := sync.OnceFunc(func() { close(release) })
	defer letRecoveryProceed()
	f.rt.update(func(r *listenRuntime) {
		r.before = func(ctx context.Context, op string) error {
			if op == "RevokeEgressLease" {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}
	})
	f.rt.fault()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not reach retirement")
	}
	if p.routes.Route(f.endpointID) != nil || p.routes.Route(other.ID) != nil || old.Route.Clients.Count() != 0 {
		t.Fatal("retirement started before both routes were suspended and old clients drained")
	}
	if err := client.conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	n, err := client.conn.Read(make([]byte, 1))
	var networkErr net.Error
	if n != 0 || err == nil || (errors.As(err, &networkErr) && networkErr.Timeout()) {
		t.Fatalf("old connection survived recovery: read %d, %v", n, err)
	}
	letRecoveryProceed()
	eventually(t, "new generation published", func() bool { return p.routes.Route(f.endpointID) != nil })
	live := f.engine.endpoints.lives(p)
	newA, newB := live[f.endpointID], live[other.ID]
	if newB == nil || newA == nil || newA.Plan.Owner != newB.Plan.Owner || newA.Plan.ReservationID != newB.Plan.ReservationID ||
		newA.Plan.ReservationID == f.holdID || newA.Plan.Owner.TunnelGeneration == old.Plan.Owner.TunnelGeneration ||
		newA.Plan.IPv4 != old.Plan.IPv4 || newA.Route.DNS == old.Route.DNS {
		t.Fatalf("endpoints did not move to one new same-IP generation: %+v", live)
	}
	if f.itemOf(t, f.endpointID, Snapshot{}).ListenerID != listenerA || f.itemOf(t, other.ID, Snapshot{}).ListenerID != listenerB {
		t.Fatal("recovery rebound listener ports")
	}
	echoThrough(t, addr, credentials, []byte("after recovery"))
	echoThrough(t, loopbackAddr(other.Port), f.credentials(t, other.ID), []byte("other after recovery"))
	if calls, streams := f.rt.recorded(0); countCalls(calls, "RevokeEgressLease") != 1 || len(streams) != 3 ||
		streams[1].Claims.Intent.TunnelGeneration != newA.Plan.Owner.TunnelGeneration ||
		streams[2].Claims.Intent.ReservationID != newB.Plan.ReservationID {
		t.Fatalf("unexpected recovery operations or stream binding: %v", calls)
	}
	if holds := f.holds(t); len(holds) != 1 || holds[0].ID != newA.Plan.ReservationID {
		t.Fatalf("recovery left multiple or incorrect holds: %+v", holds)
	}
}

func TestDoubleHopRecoveryLastEndpointStop(t *testing.T) {
	f := newListenFixtureForTopology(t, true)
	enableTestRouteRecovery(t, f)
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	f.rt.update(func(r *listenRuntime) {
		r.before = func(ctx context.Context, op string) error {
			if op == "RevokeEgressLease" {
				close(entered)
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
	})
	f.rt.fault()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not reach retirement")
	}
	if err := f.stop(); err != nil || portListening(f.port) {
		t.Fatalf("stop during recovery: %v", err)
	}
	if holds := f.holds(t); len(holds) != 1 || holds[0].ID != f.holdID {
		t.Fatalf("cancelled recovery lost the original hold: %+v", holds)
	}
	if calls, _ := f.rt.recorded(0); countCalls(calls, "RevokeEgressLease") != 1 || countCalls(calls, "ConnectRoute") != 0 {
		t.Fatalf("cancelled attempt repeated or rebuilt: %v", calls)
	}
}

func TestDoubleHopRecoveryPublication(t *testing.T) {
	for _, mode := range []string{"missing replacement", "another hold", "stopping endpoint", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			r := newEndpointRegistry()
			oldHold := "reservation_11111111111111111111111111111111"
			newHold := "reservation_22222222222222222222222222222222"
			oldOwner := control.LeaseOwner{ProfileID: testProfile, RuntimeID: testRuntime, HelperEpoch: testHelper,
				Namespace: testNamespace, TunnelGeneration: testGeneration}
			newOwner := oldOwner
			newOwner.Namespace, newOwner.TunnelGeneration = "egresslab-lab-2222222222222222", "tunnelgen_22222222222222222222222222222222"
			var p *profileServe
			next := map[string]*labops.EndpointLive{}
			for _, id := range []string{endpointA, endpointB} {
				old := testLive(id, oldHold)
				old.Plan.DoubleHop, old.Plan.Owner, old.Plan.Namespace = true, oldOwner, oldOwner.Namespace
				var err error
				p, _, err = r.join(old, nil)
				if err != nil {
					t.Fatal(err)
				}
				next[id] = testLive(id, newHold)
				next[id].Plan.DoubleHop, next[id].Plan.Owner, next[id].Plan.Namespace = true, newOwner, newOwner.Namespace
			}
			faulted := r.suspend(p)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch mode {
			case "missing replacement":
				delete(next, endpointB)
			case "another hold":
				next[endpointB].Plan.ReservationID = "reservation_33333333333333333333333333333333"
			case "stopping endpoint":
				r.served[endpointB] = &servedEndpoint{stopping: true}
			case "cancelled":
				cancel()
			}
			err := r.publishDoubleHop(ctx, p, faulted, next)
			if mode == "stopping endpoint" {
				if err != nil || p.routes.Route(endpointA) == nil || p.routes.Route(endpointB) != nil || len(p.lives) != 1 {
					t.Fatalf("publication revived a stopping endpoint or lost its peer: %v", err)
				}
			} else if err == nil || p.routes.Route(endpointA) != nil || p.routes.Route(endpointB) != nil || !p.recovering {
				t.Fatalf("incomplete or cancelled generation published: %v", err)
			}
		})
	}
}

func TestDoubleHopRecoveryCheckpointFailure(t *testing.T) {
	f := newListenFixtureForTopology(t, true)
	enableTestRouteRecovery(t, f)
	m := newTestManager(t, f.dataDir, f.engine)
	m.Wait()
	f.engine.tracker = m.track
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	f.engine.endpoints.mu.Lock()
	p := f.engine.endpoints.profiles[f.profileID]
	f.engine.endpoints.mu.Unlock()
	defer failing.Store(false)
	f.rt.update(func(r *listenRuntime) {
		r.before = func(_ context.Context, op string) error {
			if op == "PrepareEgressLease" {
				failing.Store(true)
			}
			return nil
		}
	})
	f.rt.fault()
	eventually(t, "listener stopped after failed checkpoint", func() bool { return !f.engine.endpoints.active(f.endpointID) })
	if p.routes.Route(f.endpointID) != nil || portListening(f.port) {
		t.Fatal("a failed checkpoint exposed the new generation")
	}
	if holds := f.holds(t); len(holds) != 1 || holds[0].ID == f.holdID {
		t.Fatalf("checkpoint failure lost the new hold: %+v", holds)
	}
	ops, err := m.Operations()
	if err != nil || len(ops) != 1 || ops[0].Step != "publish_routes" || ops[0].Status != OpUncertain ||
		ops[0].ErrorCode != labruntime.CodeStateUncertain ||
		ops[0].Attempt != 1 || ops[0].AttemptLimit != labops.DefaultRecoveryPolicy().MaxAttempts {
		t.Fatalf("recovery operation: %+v, %v", ops, err)
	}
}

func TestDoubleHopRecoveryControllerRestart(t *testing.T) {
	dir := t.TempDir()
	id := "op_00000000000000000000000000000001"
	store := &operationStore{path: filepath.Join(dir, operationsFile)}
	if err := store.write([]storedOperation{
		{Operation: Operation{ID: id, Kind: OpRecoverProfile, Status: OpRunning, ProfileID: testProfile,
			Step: "reserve_ip", Attempt: 1, AttemptLimit: 3, CreatedAt: time.Now().UTC()}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	engine := &fakeEngine{}
	m := newTestManager(t, dir, engine)
	m.Wait()
	op, found, err := m.Operation(id)
	if err != nil || !found || op.Status != OpInterrupted || op.Attempt != 0 || op.AttemptLimit != 0 ||
		strings.Join(engine.Calls(), ",") != "reconcile" {
		t.Fatalf("controller replayed an old recovery: %+v, %v, %v", op, err, engine.Calls())
	}
}

func TestDoubleHopRecoveryPolicyChanged(t *testing.T) {
	f := newListenFixtureForTopology(t, true)
	policy := enableTestRouteRecovery(t, f)
	m := newTestManager(t, f.dataDir, f.engine)
	m.Wait()
	f.engine.tracker = m.track
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	other := createRouteTestEndpoint(t, f, "Other endpoint", control.ProxyProtocolHTTPConnect, `{"mode":"random"}`)
	policy.MaxAttempts--
	// Simulate a policy file changed outside the GUI. The public setter refuses while serving.
	if err := f.engine.policies.set(f.profileID, policy, func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.StartEndpoint(t.Context(), other.ID, f.step); code(err) != labruntime.CodeOwnershipMismatch || portListening(other.Port) {
		t.Fatalf("endpoint joined a different recovery approval: %v", err)
	}
	f.rt.fault()
	eventually(t, "listener stopped after changed policy", func() bool { return !f.engine.endpoints.active(f.endpointID) })
	f.requireHold(t)
	ops, err := m.Operations()
	if err != nil || len(ops) != 1 || ops[0].Status != OpFailed || ops[0].Attempt != 0 {
		t.Fatalf("read-only recovery preflight was reported as mutating: %+v, %v", ops, err)
	}
}

func TestDoubleHopStartAfterAStopThatOutlastedItsWait(t *testing.T) {
	f := newListenFixtureForTopology(t, true)
	enableTestRouteRecovery(t, f)
	other := createRouteTestEndpoint(t, f, "Other SOCKS", control.ProxyProtocolSOCKS5, `{"mode":"random"}`)
	stuck, release := make(chan struct{}), make(chan struct{})
	opened := sync.OnceFunc(func() { close(stuck) })
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	f.rt.update(func(r *listenRuntime) {
		r.open = func(control.LabCapability) (labruntime.Stream, error) {
			opened()
			<-release
			return newEchoStream(), nil
		}
	})
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	f.engine.endpoints.mu.Lock()
	first := f.engine.endpoints.profiles[f.profileID].supervisor
	f.engine.endpoints.mu.Unlock()
	if first == nil {
		t.Fatal("no supervisor")
	}
	credentials := f.credentials(t, f.endpointID)
	go func() { _, _ = socksConnect(loopbackAddr(f.port), credentials, socksDestination) }()
	awaitClosed(t, "a stream that never opens", stuck)

	f.engine.stopWait = 200 * time.Millisecond
	if err := f.stop(); code(err) != labruntime.CodeStateUncertain {
		t.Fatalf("stop: %v", err)
	}
	awaitClosed(t, "the stopped supervisor", first.done)

	f.rt.update(func(r *listenRuntime) { r.open = nil })
	if err := f.engine.StartEndpoint(t.Context(), other.ID, f.step); err != nil {
		t.Fatal(err)
	}
	f.engine.endpoints.mu.Lock()
	next := f.engine.endpoints.profiles[f.profileID].supervisor
	f.engine.endpoints.mu.Unlock()
	if next == nil || next == first {
		t.Fatal("the endpoint started without a supervisor")
	}
	if lock, err := control.LockProfileRecovery(f.root, f.profileID); !errors.Is(err, control.ErrProfileSupervised) {
		if lock != nil {
			_ = lock.Close()
		}
		t.Fatalf("the recovery lock is not held: %v", err)
	}
}

func TestDoubleHopStartWhileARebuildHoldsTheProfile(t *testing.T) {
	f := newListenFixtureForTopology(t, true)
	enableTestRouteRecovery(t, f)
	recovering, err := control.LockProfileRecovery(f.root, f.profileID)
	if err != nil {
		t.Fatal(err)
	}
	defer recovering.Close()
	binding, err := control.LockProfileBinding(t.Context(), f.dataDir, f.profileID, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	unbind := sync.OnceFunc(func() { _ = binding.Close() })
	defer unbind()
	mark := f.rt.mark()

	started := make(chan error, 1)
	go func() { started <- f.start() }()
	select {
	case err := <-started:
		if code(err) != labops.CodeProfileSupervised || f.engine.endpoints.active(f.endpointID) || portListening(f.port) {
			t.Fatalf("start: %v", err)
		}
	case <-time.After(10 * time.Second):
		unbind()
		<-started
		t.Fatal("the start waited for the binding lock")
	}
	if calls, _ := f.rt.recorded(mark); len(calls) != 0 {
		t.Fatalf("helper calls %v", calls)
	}
	f.requireHold(t)
}
