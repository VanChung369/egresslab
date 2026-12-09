package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	endpointA = "proxy_000000000000000a"
	endpointB = "proxy_000000000000000b"
	holdOne   = "reservation_one"
	holdTwo   = "reservation_two"
)

func testLive(endpointID, hold string) *labops.EndpointLive {
	return &labops.EndpointLive{
		Plan: labops.EndpointPlan{
			EndpointRoute: labops.EndpointRoute{EndpointID: endpointID, ProfileID: testProfile},
			ReservationID: hold,
		},
		Route: labops.ProxyRoute{ReservationID: hold, Clients: labops.NewRouteClients()},
	}
}

type recoveryFixture struct {
	engine   *labEngine
	stored   []control.ProxyEndpoint
	profile  *profileServe
	approval *labops.RouteRecoveryApproval // a Double-hop profile's, nil for Single-hop
}

func newRecoveryFixture(t *testing.T) *recoveryFixture {
	t.Helper()

	e := newLabEngine(t.TempDir(), labops.Deps{}, nil)
	e.stopWait, e.drainWait = time.Second, 50*time.Millisecond

	return &recoveryFixture{engine: e}
}

func (f *recoveryFixture) serve(t *testing.T, endpointID, hold string) {
	t.Helper()
	f.serveWith(t, endpointID, hold, &fakeListener{reservationID: hold, ended: make(chan error, 1)})
}

func (f *recoveryFixture) serveWith(t *testing.T, endpointID, hold string, listener endpointListener) {
	t.Helper()

	endpoint := control.ProxyEndpoint{ID: endpointID, Name: endpointID, ProfileID: testProfile, Protocol: "socks5"}
	f.stored = append(f.stored, endpoint)

	if err := f.engine.endpoints.claim(endpoint); err != nil {
		t.Fatal(err)
	}

	p, _, err := f.engine.endpoints.join(testLive(endpointID, hold), f.approval)
	if err != nil {
		t.Fatal(err)
	}

	f.profile = p
	f.engine.endpoints.serve(endpointID, listener, time.Now())

	t.Cleanup(func() { _ = f.engine.endpoints.stopAll([]string{endpointID}, time.Second) })
}

func (f *recoveryFixture) state(endpointID string, snapshot Snapshot) EndpointStatus {
	for _, item := range f.engine.endpoints.view(f.stored, "", snapshot).Items {
		if item.EndpointID == endpointID {
			return item
		}
	}

	return EndpointStatus{}
}

func (f *recoveryFixture) route(endpointID string) string {
	if route := f.profile.routes.Route(endpointID); route != nil {
		return route.ReservationID
	}

	return ""
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

func TestProfileRoutesPublishACopy(t *testing.T) {
	var routes profileRoutes

	if routes.Route(endpointA) != nil {
		t.Fatal("a route before any publication")
	}

	set := map[string]*labops.EndpointLive{endpointA: testLive(endpointA, holdOne)}
	routes.Publish(set)

	set[endpointA] = testLive(endpointA, holdTwo)
	set[endpointB] = testLive(endpointB, holdTwo)

	if got := routes.Route(endpointA); got == nil || got.ReservationID != holdOne || routes.Route(endpointB) != nil {
		t.Fatalf("a published set changed with the caller's map: %+v", got)
	}

	routes.Suspend()

	if routes.Route(endpointA) != nil {
		t.Fatal("a suspended route served")
	}
}

func TestOneHoldPerProfile(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointA, holdOne)

	if _, _, err := f.engine.endpoints.join(testLive(endpointB, holdTwo), nil); code(err) != labruntime.CodeOwnershipMismatch {
		t.Fatalf("another hold joined: %v", err)
	}

	f.engine.endpoints.suspend(f.profile)

	if _, _, err := f.engine.endpoints.join(testLive(endpointB, holdOne), nil); code(err) != CodeProfileRecovering {
		t.Fatalf("joined while recovering: %v", err)
	}

	if f.state(endpointA, Snapshot{}).State != EndpointRecovering {
		t.Fatalf("state %+v", f.state(endpointA, Snapshot{}))
	}
}

func TestSupervisorReplacesEveryRouteOfTheProfile(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointA, holdOne)
	f.serve(t, endpointB, holdOne)

	var watches atomic.Int32

	recovered := make(chan struct{})

	run := supervision{
		watch: func(ctx context.Context, plan labops.EndpointPlan) error {
			if watches.Add(1) == 1 {
				return labops.ErrRouteFaulted
			}

			<-ctx.Done()

			return nil
		},
		recover: func(ctx context.Context, faulted map[string]*labops.EndpointLive, budget *labops.RecoveryBudget) error {
			defer close(recovered)

			if len(faulted) != 2 || f.route(endpointA) != "" || f.route(endpointB) != "" {
				t.Errorf("not suspended: %d faulted, routes %q %q", len(faulted), f.route(endpointA), f.route(endpointB))
			}

			if state := f.state(endpointA, readRoutes(testProfile, RouteReady, holdOne)).State; state != EndpointRecovering {
				t.Errorf("state while recovering: %s", state)
			}

			budget.Spend(time.Now())
			f.engine.endpoints.publish(f.profile, map[string]*labops.EndpointLive{
				endpointA: testLive(endpointA, holdTwo), endpointB: testLive(endpointB, holdTwo),
			})

			return nil
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)
		f.engine.supervise(ctx, f.profile, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 3}, run)
	}()

	<-recovered
	eventually(t, "the next watch", func() bool { return watches.Load() == 2 })

	if f.route(endpointA) != holdTwo || f.route(endpointB) != holdTwo {
		t.Fatalf("routes %q %q", f.route(endpointA), f.route(endpointB))
	}

	if got := f.state(endpointB, readRoutes(testProfile, RouteReady, holdTwo)); got.State != EndpointReady || got.ReservationID != holdTwo {
		t.Fatalf("after the recovery: %+v", got)
	}

	cancel()
	<-done

	if !f.engine.endpoints.active(endpointA) || !f.engine.endpoints.active(endpointB) {
		t.Fatal("an ended supervisor stopped the endpoints")
	}
}

func TestSupervisorStopsTheProfile(t *testing.T) {
	for name, tc := range map[string]struct {
		watch   error
		recover error
		code    string
	}{
		"a release it may not retry": {recover: labruntime.Errorf(labops.CodeReservationReleaseUnconfirmed, "unconfirmed"),
			code: labops.CodeReservationReleaseUnconfirmed},
		"no attempt left":    {recover: labops.ErrRecoveryExceeded, code: CodeRecoveryExhausted},
		"an uncoded failure": {recover: errors.New("failed"), code: CodeRecoveryStopped},
		"a route lost":       {watch: errors.New("route unreadable"), code: CodeRouteLost},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			f.serve(t, endpointA, holdOne)
			f.serve(t, endpointB, holdOne)

			watch := tc.watch
			if watch == nil {
				watch = labops.ErrRouteFaulted
			}

			f.engine.supervise(context.Background(), f.profile, labops.DefaultRecoveryPolicy(), supervision{
				watch: func(context.Context, labops.EndpointPlan) error { return watch },
				recover: func(context.Context, map[string]*labops.EndpointLive, *labops.RecoveryBudget) error {
					return tc.recover
				},
			})

			for _, id := range []string{endpointA, endpointB} {
				if f.engine.endpoints.active(id) {
					t.Fatalf("%s still served", id)
				}

				if got := f.state(id, Snapshot{}); got.State != EndpointFaulted || got.ErrorCode != tc.code {
					t.Fatalf("%s: %+v", id, got)
				}
			}
		})
	}
}

func TestSupervisorKeepsItsBudget(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointA, holdOne)

	recoveries := 0

	f.engine.supervise(context.Background(), f.profile, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 1},
		supervision{
			watch: func(context.Context, labops.EndpointPlan) error { return labops.ErrRouteFaulted },
			recover: func(_ context.Context, _ map[string]*labops.EndpointLive, budget *labops.RecoveryBudget) error {
				recoveries++
				budget.Spend(time.Now())
				f.engine.endpoints.publish(f.profile, map[string]*labops.EndpointLive{endpointA: testLive(endpointA, holdTwo)})

				return nil
			},
		})

	if recoveries != 1 || f.state(endpointA, Snapshot{}).ErrorCode != CodeRecoveryExhausted {
		t.Fatalf("%d recoveries, %+v", recoveries, f.state(endpointA, Snapshot{}))
	}
}

// While a second recovery runs, the endpoint shows the hold that faulted, not the one it started on.
func TestRecoveringEndpointShowsItsLastHold(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointA, holdOne)

	f.engine.endpoints.publish(f.profile, map[string]*labops.EndpointLive{endpointA: testLive(endpointA, holdTwo)})
	f.engine.endpoints.suspend(f.profile)

	if got := f.state(endpointA, Snapshot{}); got.State != EndpointRecovering || got.ReservationID != holdTwo {
		t.Fatalf("recovering: %+v", got)
	}
}

func TestSupervisorRecoversNothingOnceItsEndpointsLeft(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointA, holdOne)

	f.engine.supervise(context.Background(), f.profile, labops.DefaultRecoveryPolicy(), supervision{
		watch: func(context.Context, labops.EndpointPlan) error {
			f.engine.endpoints.leave(testProfile, endpointA)
			return labops.ErrRouteFaulted
		},
		recover: func(context.Context, map[string]*labops.EndpointLive, *labops.RecoveryBudget) error {
			t.Error("recovered a profile with no endpoint left")
			return nil
		},
	})
}

func TestARouteLostWaitsForTheStartUnderway(t *testing.T) {
	f := newRecoveryFixture(t)
	gate := &sync.Mutex{}
	f.engine.gate = gate
	f.serve(t, endpointA, holdOne)

	starting := control.ProxyEndpoint{ID: endpointB, Name: endpointB, ProfileID: testProfile, Protocol: "socks5"}
	f.stored = append(f.stored, starting)

	gate.Lock()

	if err := f.engine.endpoints.claim(starting); err != nil {
		t.Fatal(err)
	}

	if _, _, err := f.engine.endpoints.join(testLive(endpointB, holdOne), nil); err != nil {
		t.Fatal(err)
	}

	ended := make(chan struct{})

	go func() {
		defer close(ended)
		f.engine.supervise(context.Background(), f.profile, labops.DefaultRecoveryPolicy(), supervision{
			watch: func(context.Context, labops.EndpointPlan) error { return errors.New("route unreadable") },
		})
	}()

	eventually(t, "new clients refused", func() bool { return f.profile.routes.Route(endpointA) == nil })

	if !f.engine.endpoints.active(endpointA) {
		t.Fatal("stopped while a start held the gate")
	}

	f.engine.endpoints.serve(endpointB, &fakeListener{reservationID: holdOne, ended: make(chan error, 1)}, time.Now())
	gate.Unlock()
	<-ended

	for _, id := range []string{endpointA, endpointB} {
		if got := f.state(id, Snapshot{}); f.engine.endpoints.active(id) || got.ErrorCode != CodeRouteLost {
			t.Fatalf("%s: %+v", id, got)
		}
	}
}

func TestAStopOfTheLastEndpointEndsAnEndWaitingForTheGate(t *testing.T) {
	f := newRecoveryFixture(t)
	gate := &sync.Mutex{}
	f.engine.gate = gate
	f.serve(t, endpointA, holdOne)

	lock, err := control.LockProfileRecovery(t.TempDir(), testProfile)
	if err != nil {
		t.Fatal(err)
	}

	gate.Lock()
	defer gate.Unlock()

	f.engine.startSupervisor(f.profile, labops.DefaultRecoveryPolicy(), supervision{
		watch: func(context.Context, labops.EndpointPlan) error { return errors.New("route unreadable") },
	}, lock)

	eventually(t, "new clients refused", func() bool { return f.profile.routes.Route(endpointA) == nil })

	stopped := make(chan error, 1)

	go func() {
		stopped <- f.engine.StopEndpoint(context.Background(), endpointA, func(string, bool) error { return nil })
	}()

	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stop and the supervisor's end waited on each other")
	}
}

func TestAnEndedListenerLeavesBeforeItsClaim(t *testing.T) {
	f := newRecoveryFixture(t)
	listener := &fakeListener{reservationID: holdOne, ended: make(chan error, 1)}
	f.serveWith(t, endpointA, holdOne, listener)

	listener.ended <- errors.New("accept failed")

	endpoint := control.ProxyEndpoint{ID: endpointA, Name: endpointA, ProfileID: testProfile, Protocol: "socks5"}
	eventually(t, "the endpoint claimable again", func() bool { return f.engine.endpoints.claim(endpoint) == nil })

	f.engine.endpoints.mu.Lock()
	_, served := f.engine.endpoints.profiles[testProfile]
	f.engine.endpoints.mu.Unlock()

	if served {
		t.Fatal("the ended listener's route outlived its claim")
	}
}

func TestStoppingTheLastEndpointEndsItsSupervisor(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointA, holdOne)
	f.serve(t, endpointB, holdOne)

	root := t.TempDir()

	lock, err := control.LockProfileRecovery(root, testProfile)
	if err != nil {
		t.Fatal(err)
	}

	f.engine.startSupervisor(f.profile, labops.DefaultRecoveryPolicy(), supervision{
		watch: func(ctx context.Context, _ labops.EndpointPlan) error {
			<-ctx.Done()
			return nil
		},
	}, lock)

	step := func(string, bool) error { return nil }

	supervisor := f.engine.endpoints.supervisorFor(f.profile)
	if supervisor == nil {
		t.Fatal("no supervisor for the profile")
	}

	if err := f.engine.StopEndpoint(context.Background(), endpointA, step); err != nil {
		t.Fatal(err)
	}

	select {
	case <-supervisor.done:
		t.Fatal("another endpoint of the profile is served")
	default:
	}

	if err := f.engine.StopEndpoint(context.Background(), endpointB, step); err != nil {
		t.Fatal(err)
	}

	select {
	case <-supervisor.done:
	default:
		t.Fatal("the stop returned before its supervisor ended")
	}

	again, err := control.LockProfileRecovery(root, testProfile)
	if err != nil {
		t.Fatalf("the supervisor kept its lock: %v", err)
	}
	_ = again.Close()

	if f.engine.endpoints.recovering(testProfile) || len(f.engine.endpoints.endingSupervisors(testProfile)) != 0 ||
		len(f.engine.endpoints.servedFor(testProfile)) != 0 {
		t.Fatal("the profile is still served")
	}
}

// leavingFirst ends another endpoint of its profile before its own listener ends.
type leavingFirst struct {
	fakeListener
	first func()
}

func (l *leavingFirst) Serve(ctx context.Context, _ func(error)) error {
	<-ctx.Done()
	l.first()

	return nil
}

func TestAStopWaitsForTheSupervisorItsEndpointEnds(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointB, holdOne)
	f.serveWith(t, endpointA, holdOne, &leavingFirst{fakeListener: fakeListener{reservationID: holdOne}, first: func() {
		_ = f.engine.endpoints.stopAll([]string{endpointB}, time.Second)
	}})

	lock, err := control.LockProfileRecovery(t.TempDir(), testProfile)
	if err != nil {
		t.Fatal(err)
	}

	watching := make(chan struct{})

	f.engine.startSupervisor(f.profile, labops.DefaultRecoveryPolicy(), supervision{
		watch: func(ctx context.Context, _ labops.EndpointPlan) error {
			close(watching)
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond)
			return nil
		},
	}, lock)

	supervisor := f.engine.endpoints.supervisorFor(f.profile)
	<-watching

	if err := f.engine.StopEndpoint(context.Background(), endpointA, func(string, bool) error { return nil }); err != nil {
		t.Fatal(err)
	}

	select {
	case <-supervisor.done:
	default:
		t.Fatal("the stop returned before the supervisor its endpoint ended")
	}
}

func TestAStopWaitsForASupervisorWhoseProfileAlreadyLeft(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointA, holdOne)

	lock, err := control.LockProfileRecovery(t.TempDir(), testProfile)
	if err != nil {
		t.Fatal(err)
	}

	watching := make(chan struct{})

	f.engine.startSupervisor(f.profile, labops.DefaultRecoveryPolicy(), supervision{
		watch: func(ctx context.Context, _ labops.EndpointPlan) error {
			close(watching)
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond)
			return nil
		},
	}, lock)

	supervisor := f.engine.endpoints.supervisorFor(f.profile)
	<-watching

	// As the listener's own end does, before it gives up its claim.
	f.engine.endpoints.leave(testProfile, endpointA)

	if err := f.engine.StopEndpoint(context.Background(), endpointA, func(string, bool) error { return nil }); err != nil {
		t.Fatal(err)
	}

	select {
	case <-supervisor.done:
	default:
		t.Fatal("the stop returned before the supervisor of its left profile ended")
	}
}

// gateCloser records whether the operation gate was held when the recovery lock was given up.
type gateCloser struct {
	gate      *sync.Mutex
	underGate chan bool
}

func (c gateCloser) Close() error {
	held := !c.gate.TryLock()
	if !held {
		c.gate.Unlock()
	}

	c.underGate <- held

	return nil
}

func TestAnEndedProfileIsUnlockedBeforeTheGateIsFree(t *testing.T) {
	for name, approval := range map[string]*labops.RouteRecoveryApproval{"single-hop": nil, "double-hop": {}} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			f.approval = approval
			gate := &sync.Mutex{}
			f.engine.gate = gate
			f.serve(t, endpointA, holdOne)

			lock := gateCloser{gate: gate, underGate: make(chan bool, 1)}

			f.engine.startSupervisor(f.profile, labops.DefaultRecoveryPolicy(), supervision{
				watch: func(context.Context, labops.EndpointPlan) error { return errors.New("route unreadable") },
			}, lock)

			if !<-lock.underGate {
				t.Fatal("the recovery lock was given up after the gate: the next operation finds the profile supervised")
			}
		})
	}
}

func TestDrainEndsTheFaultedClients(t *testing.T) {
	f := newRecoveryFixture(t)
	f.engine.drainWait = 2 * time.Second

	live := testLive(endpointA, holdOne)

	client, leave, ok := live.Route.Clients.Join(context.Background())
	if !ok {
		t.Fatal("a new route refused a client")
	}

	go func() {
		<-client.Done()
		time.Sleep(50 * time.Millisecond)
		leave()
	}()

	started := time.Now()
	f.engine.drain(context.Background(), map[string]*labops.EndpointLive{endpointA: live})

	if waited := time.Since(started); waited > time.Second || !errors.Is(client.Err(), context.Canceled) ||
		live.Route.Clients.Count() != 0 {
		t.Fatalf("waited %v for a client the drain did not end: %v", waited, client.Err())
	}

	endless := testLive(endpointA, holdOne)
	if _, _, ok := endless.Route.Clients.Join(context.Background()); !ok {
		t.Fatal("a new route refused a client")
	}

	f.engine.drainWait = 100 * time.Millisecond
	started = time.Now()
	f.engine.drain(context.Background(), map[string]*labops.EndpointLive{endpointA: endless})

	if waited := time.Since(started); waited > time.Second {
		t.Fatalf("an endless client held the recovery for %v", waited)
	}
}

func TestASuspendedRouteTakesNoClient(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointA, holdOne)

	route := f.profile.routes.Route(endpointA)
	f.engine.endpoints.suspend(f.profile)

	if _, _, ok := route.Clients.Join(context.Background()); ok {
		t.Fatal("a client read the route before the suspend and joined it after")
	}
}

func TestStopAllStopsPastASlowEndpoint(t *testing.T) {
	f := newRecoveryFixture(t)
	f.engine.stopWait = 100 * time.Millisecond
	f.serveWith(t, endpointA, holdOne, &fakeListener{reservationID: holdOne, ended: make(chan error, 1), linger: time.Second})
	f.serve(t, endpointB, holdOne)

	err := f.engine.StopProfileEndpoints(context.Background(), testProfile, func(string, bool) error { return nil })
	if code(err) != labruntime.CodeStateUncertain || !strings.Contains(err.Error(), endpointA) ||
		strings.Contains(err.Error(), endpointB) {
		t.Fatalf("stop all: %v", err)
	}

	if f.engine.endpoints.active(endpointB) {
		t.Fatal("a slow endpoint kept the next one served")
	}
}

// unreconciled runs the lab engine's operations with no runtime to reconcile.
type unreconciled struct{ *labEngine }

func (unreconciled) Reconcile(context.Context) Snapshot { return Snapshot{} }

func TestAStopEndsARecoveryHoldingTheGate(t *testing.T) {
	f := newRecoveryFixture(t)
	gate := &sync.Mutex{}
	f.engine.gate = gate

	m := NewManager(t.TempDir(), unreconciled{f.engine}, gate, time.Now, nil)
	m.Wait()

	f.serve(t, endpointA, holdOne)

	lock, err := control.LockProfileRecovery(t.TempDir(), testProfile)
	if err != nil {
		t.Fatal(err)
	}

	holding := make(chan struct{})

	f.engine.startSupervisor(f.profile, labops.DefaultRecoveryPolicy(), supervision{
		watch: func(context.Context, labops.EndpointPlan) error { return labops.ErrRouteFaulted },
		recover: func(ctx context.Context, _ map[string]*labops.EndpointLive, _ *labops.RecoveryBudget) error {
			if err := lockGate(ctx, gate); err != nil {
				return err
			}
			defer gate.Unlock()

			close(holding)
			<-ctx.Done()

			return ctx.Err()
		},
	}, lock)

	supervisor := f.engine.endpoints.supervisorFor(f.profile)
	<-holding

	op, err := m.Submit(OperationRequest{Kind: OpStopProxy, EndpointID: endpointA})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-supervisor.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the recovery kept the gate past the stop")
	}

	m.Wait()

	if got, _, _ := m.Operation(op.ID); got.Status != OpSucceeded || f.engine.endpoints.active(endpointA) {
		t.Fatalf("stop: %+v", got)
	}
}

func TestAStopWaitsForTheRecoveryItCancelled(t *testing.T) {
	f := newRecoveryFixture(t)
	gate := &sync.Mutex{}
	f.engine.gate = gate

	m := NewManager(t.TempDir(), unreconciled{f.engine}, gate, time.Now, nil)
	m.Wait()

	f.serve(t, endpointA, holdOne)

	lock, err := control.LockProfileRecovery(t.TempDir(), testProfile)
	if err != nil {
		t.Fatal(err)
	}

	holding := make(chan struct{})

	f.engine.startSupervisor(f.profile, labops.DefaultRecoveryPolicy(), supervision{
		watch: func(context.Context, labops.EndpointPlan) error { return labops.ErrRouteFaulted },
		recover: func(ctx context.Context, _ map[string]*labops.EndpointLive, _ *labops.RecoveryBudget) error {
			if err := lockGate(ctx, gate); err != nil {
				return err
			}

			close(holding)
			<-ctx.Done()

			// The stop's worker takes the gate only once the listener has left the registry.
			for f.engine.endpoints.active(endpointA) {
				time.Sleep(time.Millisecond)
			}

			gate.Unlock()

			// The recovery still writes its outcome after the gate is free.
			time.Sleep(200 * time.Millisecond)

			return ctx.Err()
		},
	}, lock)

	supervisor := f.engine.endpoints.supervisorFor(f.profile)
	<-holding

	op, err := m.Submit(OperationRequest{Kind: OpStopProxy, EndpointID: endpointA})
	if err != nil {
		t.Fatal(err)
	}

	m.Wait()

	select {
	case <-supervisor.done:
	default:
		t.Fatal("the stop ended while the recovery it cancelled still held the profile's lock")
	}

	if got, _, _ := m.Operation(op.ID); got.Status != OpSucceeded {
		t.Fatalf("stop: %+v", got)
	}
}

func TestAFailedStartKeepsTheProfileOfAnEndedListener(t *testing.T) {
	f := newRecoveryFixture(t)
	f.serve(t, endpointA, holdOne)

	if err := f.engine.endpoints.stopAll([]string{endpointA}, time.Second); err != nil {
		t.Fatal(err)
	}

	if err := f.engine.endpoints.claim(f.stored[0]); err != nil {
		t.Fatal(err)
	}

	f.engine.endpoints.unclaim(endpointA)

	if got := f.engine.endpoints.profileOf(endpointA); got != testProfile {
		t.Fatalf("after a failed start the next stop would wait for no supervisor: %q", got)
	}
}

func TestAnUnrecordedRecoveryPhaseDoesNotRun(t *testing.T) {
	f := newRecoveryFixture(t)
	gate := &sync.Mutex{}

	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	m.Wait()

	f.engine.gate, f.engine.tracker = gate, m.track

	failWrites(t)

	policy := labops.DefaultRecoveryPolicy()
	faulted := map[string]*labops.EndpointLive{endpointA: testLive(endpointA, holdOne)}

	err := f.engine.recoverProfile(context.Background(), &profileServe{profileID: testProfile}, &labops.Session{}, nil,
		policy, labops.NewRecoveryBudget(policy), faulted)
	if code(err) != CodeOperationStore {
		t.Fatalf("a release ran without its intent recorded: %v", err)
	}

	ops, _ := m.Operations()
	if len(ops) != 1 || ops[0].Status != OpFailed || ops[0].ErrorCode != CodeOperationStore {
		t.Fatalf("%+v", ops)
	}
}

func TestLockGateEndsWithItsContext(t *testing.T) {
	gate := &sync.Mutex{}
	gate.Lock()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if err := lockGate(ctx, gate); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waited for a held gate: %v", err)
	}

	gate.Unlock()

	ended, end := context.WithCancel(context.Background())
	end()

	if err := lockGate(ended, gate); !errors.Is(err, context.Canceled) || !gate.TryLock() {
		t.Fatalf("an ended context took the free gate: %v", err)
	}

	gate.Unlock()

	if err := lockGate(context.Background(), gate); err != nil || gate.TryLock() {
		t.Fatalf("free gate: %v", err)
	}
}

func TestTrackedRecoveryIsRecorded(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, &fakeEngine{}, &sync.Mutex{}, time.Now, nil)
	m.Wait()

	exhausted := m.track(OpRecoverProfile, testProfile)
	exhausted.step("attempt", true)
	exhausted.finish(context.Background(), labops.ErrRecoveryExceeded)

	stopped, cancel := context.WithCancel(context.Background())
	cancel()

	interrupted := m.track(OpRecoverProfile, testProfile)
	interrupted.step("release", true)
	interrupted.finish(stopped, context.Canceled)

	running := m.track(OpRecoverProfile, testProfile)
	running.step("attempt", true)

	for _, want := range []struct {
		id     string
		status OperationStatus
		code   string
	}{
		{exhausted.op.ID, OpFailed, CodeRecoveryExhausted},
		{interrupted.op.ID, OpInterrupted, ""},
		{running.op.ID, OpRunning, ""},
	} {
		if op, ok, _ := m.Operation(want.id); !ok || op.Kind != OpRecoverProfile || op.Status != want.status || op.ErrorCode != want.code {
			t.Fatalf("%+v", op)
		}
	}

	if _, err := m.Submit(OperationRequest{Kind: OpDisconnect, ProfileID: testProfile}); err != nil {
		t.Fatalf("a recovery refused an operation: %v", err)
	}
	m.Wait()

	restarted := NewManager(dir, &fakeEngine{}, &sync.Mutex{}, time.Now, nil)
	restarted.Wait()

	if op, ok, _ := restarted.Operation(running.op.ID); !ok || op.Status != OpInterrupted {
		t.Fatalf("after a restart: %+v", op)
	}
}

func TestLostListenersAreReported(t *testing.T) {
	f := newEndpointFixture(t)
	f.engine.endpoints.record = newServedRecord(f.dataDir)

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	recorded, err := f.engine.endpoints.record.read()
	if err != nil || len(recorded) != 1 || recorded[0] != f.endpointID {
		t.Fatalf("recorded %v, %v", recorded, err)
	}

	next := newEndpointRegistry()
	next.record = newServedRecord(f.dataDir)
	next.reportLost()

	stored, err := storedEndpoints(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}

	if got := next.view(stored, "", Snapshot{}).Items[0]; got.State != EndpointFaulted || got.ErrorCode != CodeListenerLost {
		t.Fatalf("after a restart: %+v", got)
	}

	if lost, err := next.record.takeLost(); len(lost) != 0 || err != nil {
		t.Fatalf("reported twice: %v %v", lost, err)
	}

	if err := f.stop(); err != nil {
		t.Fatal(err)
	}

	if recorded, err := f.engine.endpoints.record.read(); err != nil || len(recorded) != 0 {
		t.Fatalf("a stopped endpoint still recorded: %v %v", recorded, err)
	}
}

func TestLostListenersAreReportedWhenTheRecordStays(t *testing.T) {
	f := newEndpointFixture(t)
	f.engine.endpoints.record = newServedRecord(f.dataDir)

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	failWrites(t)

	next := newEndpointRegistry()
	next.record = newServedRecord(f.dataDir)
	next.reportLost()

	stored, err := storedEndpoints(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}

	if got := next.view(stored, "", Snapshot{}).Items[0]; got.State != EndpointFaulted || got.ErrorCode != CodeListenerLost {
		t.Fatalf("after a restart: %+v", got)
	}
}

func TestUnreadableServedRecordRefusesNoStart(t *testing.T) {
	f := newEndpointFixture(t)
	f.engine.endpoints.record = newServedRecord(f.dataDir)

	if err := os.WriteFile(filepath.Join(f.dataDir, servedEndpointsFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := f.start(); code(err) != CodeOperationStore || f.listens != 0 {
		t.Fatalf("start with an unreadable record: %v", err)
	}

	f.engine.endpoints.reportLost()

	if err := f.start(); err != nil {
		t.Fatalf("start after the startup cleared the record: %v", err)
	}
}

type meteredListener struct{ *fakeListener }

func (meteredListener) Metrics() labops.ProxyMetricsView {
	return labops.ProxyMetricsView{ActiveConnections: 2, Accepted: 5, Failures: 1, BytesSent: 10, BytesReceived: 20}
}

func TestServedEndpointShowsItsMetrics(t *testing.T) {
	f := newEndpointFixture(t)
	f.engine.listen = func(ctx context.Context, endpointID string, step Step) (endpointListener, error) {
		return meteredListener{f.listener}, step("listen", false)
	}

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	want := labops.ProxyMetricsView{ActiveConnections: 2, Accepted: 5, Failures: 1, BytesSent: 10, BytesReceived: 20}

	if got := f.state(t, readRoutes(f.profileID, RouteReady, testHold)); got.Metrics == nil || *got.Metrics != want {
		t.Fatalf("served: %+v", got)
	}

	if err := f.stop(); err != nil {
		t.Fatal(err)
	}

	if got := f.state(t, Snapshot{}); got.Metrics != nil {
		t.Fatalf("stopped: %+v", got)
	}
}

func TestShutdownEndsSupervisorsAndOperations(t *testing.T) {
	f := newRecoveryFixture(t)
	gate := &sync.Mutex{}
	f.engine.gate = gate

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	running := make(chan struct{})
	m := newManagerContext(ctx, t.TempDir(), &fakeEngine{connect: func(ctx context.Context, _ Step) (string, error) {
		close(running)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		return "", ctx.Err()
	}}, gate, time.Now, nil, nil, nil)
	m.Wait()

	f.serve(t, endpointA, holdOne)

	lock, err := control.LockProfileRecovery(t.TempDir(), testProfile)
	if err != nil {
		t.Fatal(err)
	}

	watching := make(chan struct{})
	f.engine.startSupervisor(f.profile, labops.DefaultRecoveryPolicy(), supervision{
		watch: func(ctx context.Context, _ labops.EndpointPlan) error {
			close(watching)
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond)
			return nil
		},
	}, lock)

	supervisor := f.engine.endpoints.supervisorFor(f.profile)
	<-watching

	op, err := m.Submit(OperationRequest{Kind: OpConnect, ProfileID: testProfile, RuntimeID: testRuntime})
	if err != nil {
		t.Fatal(err)
	}
	<-running

	budget, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()

	if err := shutdown(budget, cancel, f.engine, m); err != nil {
		t.Fatal(err)
	}

	select {
	case <-supervisor.done:
	default:
		t.Fatal("the shutdown returned before the supervisor ended")
	}

	if got, _, _ := m.Operation(op.ID); got.active() {
		t.Fatalf("the shutdown returned before the operation ended: %+v", got)
	}
}

func TestShutdownGivesUpAtItsBudget(t *testing.T) {
	f := newRecoveryFixture(t)
	gate := &sync.Mutex{}
	f.engine.gate = gate

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	release := make(chan struct{})
	defer close(release)

	running := make(chan struct{})
	m := newManagerContext(ctx, t.TempDir(), &fakeEngine{connect: func(context.Context, Step) (string, error) {
		close(running)
		<-release
		return "", nil
	}}, gate, time.Now, nil, nil, nil)
	m.Wait()
	// The released operation still writes its record: the temporary directories go only after it.
	t.Cleanup(m.Wait)

	if _, err := m.Submit(OperationRequest{Kind: OpConnect, ProfileID: testProfile, RuntimeID: testRuntime}); err != nil {
		t.Fatal(err)
	}
	<-running

	budget, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()

	started := time.Now()
	if err := shutdown(budget, cancel, f.engine, m); code(err) != labruntime.CodeStateUncertain || time.Since(started) > time.Second {
		t.Fatalf("shutdown after %v: %v", time.Since(started), err)
	}

	if _, err := m.Submit(OperationRequest{Kind: OpConnect, ProfileID: testProfile, RuntimeID: testRuntime}); err == nil {
		t.Fatal("an operation was admitted after the shutdown")
	}
}

func TestShutdownKeepsItsBudgetWhileARecordIsWritten(t *testing.T) {
	m := newManagerContext(context.Background(), t.TempDir(), &fakeEngine{}, &sync.Mutex{}, time.Now, nil, nil, nil)
	m.Wait()

	m.mu.Lock()
	unlocked := false
	unlock := func() {
		if !unlocked {
			unlocked = true
			m.mu.Unlock()
		}
	}
	defer unlock()

	budget, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()

	result := make(chan error, 1)
	go func() { result <- m.await(budget) }()

	select {
	case err := <-result:
		if code(err) != labruntime.CodeStateUncertain {
			t.Fatalf("shutdown during a record write: %v", err)
		}
	case <-time.After(2 * time.Second):
		unlock()
		<-result
		t.Fatal("the shutdown waited for a record write past its budget")
	}

	unlock()

	if _, err := m.Submit(OperationRequest{Kind: OpConnect, ProfileID: testProfile, RuntimeID: testRuntime}); err == nil {
		t.Fatal("an operation was admitted after the shutdown")
	}
}
