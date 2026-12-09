package desktop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const recoveredNamespace = "egresslab-lab-0000000000000002" // the first lab a recovery makes

// labChanges are the helper calls that change the lab or its lease.
var labChanges = []string{"RevokeEgressLease", "DeleteLab", "CreateLab", "ConnectTunnel", "ReserveEgressCandidate",
	"PrepareEgressLease"}

// recoveringFixture serves two endpoints of one profile through the real listenEndpoint with the
// profile's recovery policy on: their supervisor runs WatchRoute and labops.Recovery against
// listenRuntime, recorded by a Manager as the app's are.
type recoveringFixture struct {
	*listenFixture
	m          *Manager
	events     *eventLog
	logged     lockedBuffer // the controller's log, where a recovery attempt's failure shows
	second     string
	secondPort int

	mu       sync.Mutex
	trail    []string // "phase: call" for each lab change a running recovery made
	pauseOp  string
	paused   chan struct{}
	resume   chan struct{}
	resumeFn func()
}

func newRecoveringFixture(t *testing.T, policy labops.RecoveryPolicy) *recoveringFixture {
	t.Helper()

	f := &recoveringFixture{listenFixture: newListenFixture(t), events: newEventLog(time.Now)}

	// The first endpoint's port is kept taken, so the second's is another.
	held, err := net.Listen("tcp4", loopbackAddr(f.port))
	if err != nil {
		t.Fatal(err)
	}

	f.secondPort = freeLoopbackPort(t)
	_ = held.Close()

	endpoint, err := f.store.CreateEndpoint("Second", control.ProxyProtocolSOCKS5, f.profileID, f.secondPort)
	if err != nil {
		t.Fatal(err)
	}

	f.second = endpoint.ID

	if err := f.engine.policies.set(f.profileID, policy, func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}

	f.engine.recoveryTimings = labops.RecoveryTimings{Poll: 10 * time.Millisecond, Unreadable: 3, ReadBusyLimit: 2 * time.Second,
		Backoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Probes: 1, ProbeGap: time.Millisecond,
		Releases: 3, ReleaseGap: 10 * time.Millisecond, OpTimeout: 30 * time.Second, BusyWait: 500 * time.Millisecond,
		BusyGap: 5 * time.Millisecond, BindingWait: 5 * time.Second}
	f.engine.drainWait = time.Second

	// Restored after the cleanup below, which stops the supervisors.
	previous := log.Writer()
	log.SetOutput(io.MultiWriter(previous, &f.logged))
	t.Cleanup(func() { log.SetOutput(previous) })

	gate := &sync.Mutex{}
	f.engine.gate = gate
	f.engine.endpoints.events = f.events
	f.m = newManager(f.dataDir, unreconciled{f.engine}, gate, time.Now, nil, f.events, nil)
	f.m.Wait()
	f.engine.tracker = f.m.track

	f.resume = make(chan struct{})
	f.resumeFn = sync.OnceFunc(func() { close(f.resume) })
	f.rt.update(func(r *listenRuntime) { r.before = f.before })

	t.Cleanup(func() {
		f.resumeFn()
		_ = f.engine.endpoints.stopAll([]string{f.endpointID, f.second}, 5*time.Second)

		f.engine.endpoints.mu.Lock()
		running := slices.Collect(maps.Keys(f.engine.endpoints.supervisors))
		f.engine.endpoints.mu.Unlock()

		for _, supervisor := range running {
			select {
			case <-supervisor.done:
			case <-time.After(10 * time.Second):
				t.Error("a supervisor did not end")
			}
		}

		f.m.Wait()
	})

	return f
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func (f *recoveringFixture) recoveryStep() string {
	ops, _ := f.m.Operations()

	for _, op := range ops {
		if op.Kind == OpRecoverProfile && op.Status == OpRunning {
			return op.Step
		}
	}

	return ""
}

func (f *recoveringFixture) before(ctx context.Context, call string) error {
	op := strings.Fields(call)[0]

	if step := f.recoveryStep(); step != "" && slices.Contains(labChanges, op) {
		f.mu.Lock()
		f.trail = append(f.trail, step+": "+call)
		f.mu.Unlock()
	}

	f.mu.Lock()
	pause := op == f.pauseOp && f.paused != nil
	paused := f.paused
	if pause {
		f.pauseOp = ""
	}
	f.mu.Unlock()

	if !pause {
		return nil
	}

	close(paused)

	select {
	case <-f.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// pauseAt makes the next call to op wait for resumeFn or the end of its context; the channel closes
// once it waits.
func (f *recoveringFixture) pauseAt(op string) <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.pauseOp, f.paused = op, make(chan struct{})

	return f.paused
}

func (f *recoveringFixture) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.trail)
}

func awaitClosed(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out: ", what)
	}
}

func (f *recoveringFixture) startBoth(t *testing.T) {
	t.Helper()

	op, err := f.m.Submit(OperationRequest{Kind: OpStartProfile, ProfileID: f.profileID})
	if err != nil {
		t.Fatal(err)
	}

	f.m.Wait()

	if got, _, _ := f.m.Operation(op.ID); got.Status != OpSucceeded {
		t.Fatalf("start: %+v", got)
	}

	for _, id := range []string{f.endpointID, f.second} {
		if got := f.itemOf(t, id, readRoutes(f.profileID, RouteReady, f.holdID)); got.State != EndpointReady {
			t.Fatalf("started: %+v", got)
		}
	}
}

func (f *recoveringFixture) recoveryEvents() []Event {
	out := []Event{}

	for _, e := range f.events.since(0).Items {
		if strings.HasPrefix(e.Code, "recovery.") || strings.HasPrefix(e.Code, "operation."+string(OpRecoverProfile)+".") {
			out = append(out, e)
		}
	}

	return out
}

func (f *recoveringFixture) awaitEvent(t *testing.T, code string) {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); !slices.Contains(codes(f.recoveryEvents()), code); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			skipIfClockStepped(t, f.began, f.logged.String())
			t.Fatalf("timed out: %s; events %v", code, codes(f.recoveryEvents()))
		}
	}
}

func (f *recoveringFixture) recoveries() []Operation {
	ops, _ := f.m.Operations()

	return slices.DeleteFunc(ops, func(op Operation) bool { return op.Kind != OpRecoverProfile })
}

func recoveryCodes(statuses ...OperationStatus) []string {
	out := []string{}
	for _, status := range statuses {
		out = append(out, "operation."+string(OpRecoverProfile)+"."+string(status))
	}

	return out
}

// requireEnded: both endpoints show state and errorCode, their ports are free, and nothing of the
// profile is left in the registry, its supervisor included.
func (f *recoveringFixture) requireEnded(t *testing.T, state, errorCode string) {
	t.Helper()

	var got []EndpointStatus

	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got = []EndpointStatus{f.itemOf(t, f.endpointID, Snapshot{}), f.itemOf(t, f.second, Snapshot{})}
		if got[0].State == state && got[0].ErrorCode == errorCode && got[1].State == state && got[1].ErrorCode == errorCode {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("endpoints %+v, want %s %s", got, state, errorCode)
		}
	}

	for _, port := range []int{f.port, f.secondPort} {
		if portListening(port) {
			t.Fatalf("port %d is still bound", port)
		}
	}

	eventually(t, "the profile leaves the registry", func() bool {
		f.engine.endpoints.mu.Lock()
		defer f.engine.endpoints.mu.Unlock()

		return f.engine.endpoints.profiles[f.profileID] == nil && len(f.engine.endpoints.supervisors) == 0
	})
}

func (f *recoveringFixture) boundNamespace(t *testing.T) string {
	t.Helper()

	state, err := control.LoadRuntimeState(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}

	binding, _ := state.Binding(f.profileID)

	return binding.Namespace
}

func TestRecoveryReplacesTheRouteThroughTheRuntime(t *testing.T) {
	f := newRecoveringFixture(t, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 3})
	f.startBoth(t)

	clients := []struct {
		id, addr string
		served   control.EndpointCredentials
	}{
		{f.endpointID, loopbackAddr(f.port), f.credentials(t, f.endpointID)},
		{f.second, loopbackAddr(f.secondPort), f.credentials(t, f.second)},
	}

	open, err := socksConnect(clients[0].addr, clients[0].served, socksDestination)
	if err != nil || open.conn == nil {
		t.Fatalf("%+v %v", open, err)
	}
	defer open.conn.Close()

	ping := make([]byte, 4)
	if _, err := open.conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadFull(open.conn, ping); err != nil || string(ping) != "ping" {
		t.Fatalf("%q %v", ping, err)
	}

	paused := f.pauseAt("CreateLab")
	_, before := f.rt.recorded(0)

	f.rt.fault()
	awaitClosed(t, "the recovery's CreateLab", paused)

	for _, c := range clients {
		if got := f.itemOf(t, c.id, Snapshot{}); got.State != EndpointRecovering || got.ReservationID != f.holdID {
			t.Fatalf("suspended: %+v", got)
		}
	}

	if answer, err := socksConnect(clients[1].addr, clients[1].served, socksDestination); answer.reply != 2 || err != nil {
		t.Fatalf("a client while suspended: %+v %v", answer, err)
	}

	if _, err := f.m.Submit(OperationRequest{Kind: OpCheckConnection, EndpointID: f.second,
		CheckURL: "https://example.com/ip"}); code(err) != CodeProfileRecovering {
		t.Fatalf("a check while suspended: %v", err)
	}

	_ = open.conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	var timeout net.Error
	if _, err := open.conn.Read(ping); err == nil || (errors.As(err, &timeout) && timeout.Timeout()) {
		t.Fatalf("a tunnel open across the fault was not drained: %v", err)
	}

	if holds := f.holds(t); len(holds) != 0 {
		t.Fatalf("the faulted hold is kept: %+v", holds)
	}

	released := []string{"release: RevokeEgressLease", "release: DeleteLab " + testNamespace, "attempt: CreateLab"}
	if got := f.recorded(); !slices.Equal(got, released) {
		t.Fatalf("before the new lab: %v", got)
	}

	if _, streams := f.rt.recorded(0); len(streams) != len(before) {
		t.Fatalf("%d streams opened while suspended", len(streams)-len(before))
	}

	f.resumeFn()
	f.awaitEvent(t, EventRouteReplaced)

	holds := f.holds(t)
	namespace, state := f.rt.lab()

	if len(holds) != 1 || holds[0].ID == f.holdID || holds[0].IPv4 != netip.MustParseAddr("8.8.4.4") ||
		holds[0].Owner.Namespace != recoveredNamespace || namespace != recoveredNamespace || state != control.LabTunnelConfigured {
		skipIfClockStepped(t, f.began, f.logged.String()) // a refused reservation costs an attempt and its lab
		t.Fatalf("holds %+v, lab %s %s", holds, namespace, state)
	}

	replaced := holds[0].ID

	if got, want := f.recorded(), append(released, "attempt: ConnectTunnel", "attempt: ReserveEgressCandidate",
		"attempt: PrepareEgressLease"); !slices.Equal(got, want) {
		t.Fatalf("lab changes %v, want %v", got, want)
	}

	for _, c := range clients {
		if got := f.itemOf(t, c.id, readRoutes(f.profileID, RouteReady, replaced)); got.State != EndpointReady ||
			got.ReservationID != replaced {
			t.Fatalf("published: %+v", got)
		}

		echoThrough(t, c.addr, c.served, []byte("after the recovery"))
	}

	_, streams := f.rt.recorded(0)
	if after := streams[len(before):]; len(after) != 2 || after[0].Claims.Intent.ReservationID != replaced ||
		after[1].Claims.Intent.ReservationID != replaced {
		t.Fatalf("streams after the recovery: %+v", after)
	}

	events := f.recoveryEvents()
	want := append(append([]string{EventRouteFaulted}, recoveryCodes(OpRunning, OpRunning, OpSucceeded)...), EventRouteReplaced)

	if !slices.Equal(codes(events), want) || events[0].ReservationID != f.holdID || events[4].ReservationID != replaced {
		t.Fatalf("events %+v", events)
	}

	if ops := f.recoveries(); len(ops) != 1 || ops[0].Status != OpSucceeded || ops[0].Step != "publish_routes" ||
		ops[0].Attempt != 1 || ops[0].AttemptLimit != 3 {
		t.Fatalf("recoveries %+v", ops)
	}
}

func TestRecoveryExhaustedLeavesNoHoldAndNoLab(t *testing.T) {
	f := newRecoveringFixture(t, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 1})
	f.startBoth(t)

	f.rt.update(func(r *listenRuntime) { r.probeIP = netip.MustParseAddr("8.8.8.8") })
	f.rt.fault()

	f.awaitEvent(t, EventRecoveryEnded)
	f.requireEnded(t, EndpointFaulted, CodeRecoveryExhausted)

	events := f.recoveryEvents()
	want := append(append([]string{EventRouteFaulted}, recoveryCodes(OpRunning, OpRunning, OpFailed)...), EventRecoveryEnded)

	if !slices.Equal(codes(events), want) || events[3].ErrorCode != CodeRecoveryExhausted ||
		events[4].ErrorCode != CodeRecoveryExhausted {
		t.Fatalf("events %+v", events)
	}

	stopped := map[string]string{}
	for _, e := range f.events.since(0).Items {
		if e.Code == EventEndpointStopped {
			stopped[e.EndpointID] = e.ErrorCode
		}
	}

	if len(stopped) != 2 || stopped[f.endpointID] != CodeRecoveryExhausted || stopped[f.second] != CodeRecoveryExhausted {
		t.Fatalf("endpoint stops %v", stopped)
	}

	if ops := f.recoveries(); len(ops) != 1 || ops[0].Status != OpFailed || ops[0].ErrorCode != CodeRecoveryExhausted {
		t.Fatalf("recoveries %+v", ops)
	}

	want = []string{"release: RevokeEgressLease", "release: DeleteLab " + testNamespace, "attempt: CreateLab",
		"attempt: ConnectTunnel", "attempt: DeleteLab " + recoveredNamespace}
	if got := f.recorded(); !slices.Equal(got, want) {
		t.Fatalf("lab changes %v, want %v", got, want)
	}

	if namespace, _ := f.rt.lab(); namespace != "" || f.boundNamespace(t) != "" || len(f.holds(t)) != 0 {
		t.Fatalf("left: lab %q, bound %q, holds %+v", namespace, f.boundNamespace(t), f.holds(t))
	}
}

// With no attempt left, a fault ends the endpoints and leaves the hold and the faulted lab for the
// user.
func TestRecoveryWithNoAttemptLeftReleasesNothing(t *testing.T) {
	f := newRecoveringFixture(t, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 1})
	f.startBoth(t)

	f.rt.fault()
	f.awaitEvent(t, EventRouteReplaced)

	replaced := f.holds(t)
	mark := f.rt.mark()

	f.rt.fault()
	f.awaitEvent(t, EventRecoveryNoMore)
	f.requireEnded(t, EndpointFaulted, CodeRecoveryExhausted)

	if calls, _ := f.rt.recorded(mark); len(calls) != 0 {
		t.Fatalf("calls after the second fault: %v", calls)
	}

	if holds := f.holds(t); len(replaced) != 1 || len(holds) != 1 || holds[0].ID != replaced[0].ID {
		t.Fatalf("holds %+v, before %+v", holds, replaced)
	}

	if namespace, state := f.rt.lab(); namespace != recoveredNamespace || state != control.LabFaulted {
		t.Fatalf("lab %s %s", namespace, state)
	}

	events := f.recoveryEvents()
	want := append(append([]string{EventRouteFaulted}, recoveryCodes(OpRunning, OpRunning, OpSucceeded)...), EventRouteReplaced,
		EventRouteFaulted, EventRecoveryNoMore)

	if !slices.Equal(codes(events), want) || events[6].ErrorCode != CodeRecoveryExhausted {
		t.Fatalf("events %+v", events)
	}

	if ops := f.recoveries(); len(ops) != 1 || ops[0].Status != OpSucceeded {
		t.Fatalf("recoveries %+v", ops)
	}
}

// joinRoute counts a client on the endpoint's served route; its context ends at the drain.
func (f *recoveringFixture) joinRoute(t *testing.T, endpointID string) (context.Context, func()) {
	t.Helper()

	f.engine.endpoints.mu.Lock()
	p := f.engine.endpoints.profiles[f.profileID]
	f.engine.endpoints.mu.Unlock()

	live := f.engine.endpoints.lives(p)[endpointID]
	if live == nil {
		t.Fatal("the endpoint is not served")
	}

	client, leave, ok := live.Route.Clients.Join(context.Background())
	if !ok {
		t.Fatal("a ready route refused a client")
	}

	return client, leave
}

func TestRecoveryRefusesWhileFaultedClientsRemain(t *testing.T) {
	f := newRecoveringFixture(t, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 1})
	f.engine.drainWait = 50 * time.Millisecond
	f.startBoth(t)

	_, leave := f.joinRoute(t, f.endpointID)
	t.Cleanup(leave)

	f.rt.fault()
	f.awaitEvent(t, EventRecoveryEnded)
	f.requireEnded(t, EndpointFaulted, CodeRecoveryStopped)

	if got := f.recorded(); len(got) != 0 {
		t.Fatalf("a recovery with a client left changed the lab: %v", got)
	}

	if holds := f.holds(t); len(holds) != 1 || holds[0].ID != f.holdID {
		t.Fatalf("the faulted hold was not kept: %+v", holds)
	}
}

// submit runs one operation as the app does and returns how it ended.
func (f *recoveringFixture) submit(t *testing.T, r OperationRequest) Operation {
	t.Helper()

	op, err := f.m.Submit(r)
	if err != nil {
		t.Fatal(err)
	}

	f.m.Wait()

	got, _, _ := f.m.Operation(op.ID)

	return got
}

// requireRoute reconciles and requires the profile's route as given, with no hold.
func (f *recoveringFixture) requireRoute(t *testing.T, state, namespace, labState string) {
	t.Helper()

	snapshot := f.engine.Reconcile(context.Background())

	for _, r := range snapshot.Routes {
		if r.ProfileID != f.profileID {
			continue
		}

		if r.State != state || r.Namespace != namespace || r.LabState != labState || r.ReservationID != "" || r.ErrorCode != "" {
			t.Fatalf("route %+v, want %s %q %q", r, state, namespace, labState)
		}

		return
	}

	t.Fatalf("no route of the profile in %+v", snapshot)
}

// The app's Stop endpoints of the profile, while its recovery holds the operation gate inside an
// attempt. A stop is never a Disconnect: the attempt's lab is left, bound, for the user's.
func TestStopProfileEndsARecoveryMidAttempt(t *testing.T) {
	for _, c := range []struct {
		name     string
		finishes bool // the helper configures the tunnel although the call was cut off
		state    string
	}{
		{"cut off ConnectTunnel changes nothing", false, control.LabSealed},
		{"cut off ConnectTunnel finishes", true, control.LabTunnelConfigured},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRecoveringFixture(t, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 3})

			if c.finishes {
				f.rt.update(func(r *listenRuntime) {
					r.before = func(ctx context.Context, call string) error {
						err := f.before(ctx, call)
						if err != nil && call == "ConnectTunnel" {
							f.rt.update(func(r *listenRuntime) {
								r.tunnels++
								r.generation, r.state = fmt.Sprintf("tunnelgen_%032x", r.tunnels), control.LabTunnelConfigured
							})
						}
						return err
					}
				})
			}

			f.startBoth(t)

			f.engine.endpoints.mu.Lock()
			supervisor := f.engine.endpoints.profiles[f.profileID].supervisor
			f.engine.endpoints.mu.Unlock()

			paused := f.pauseAt("ConnectTunnel")

			f.rt.fault()
			awaitClosed(t, "the recovery's ConnectTunnel", paused)

			if f.engine.gate.TryLock() {
				f.engine.gate.Unlock()
				t.Fatal("the attempt does not hold the operation gate")
			}

			mark := f.rt.mark()

			op, err := f.m.Submit(OperationRequest{Kind: OpStopProfile, ProfileID: f.profileID})
			if err != nil {
				t.Fatal(err)
			}

			waited := make(chan struct{})
			go func() {
				f.m.Wait()
				close(waited)
			}()

			awaitClosed(t, "the stop", waited)
			awaitClosed(t, "the supervisor", supervisor.done)

			if got, _, _ := f.m.Operation(op.ID); got.Status != OpSucceeded {
				t.Fatalf("stop: %+v", got)
			}

			f.requireEnded(t, EndpointStopped, "")
			time.Sleep(10 * f.engine.recoveryTimings.Poll)
			f.requireEnded(t, EndpointStopped, "")

			if ops := f.recoveries(); len(ops) != 1 || ops[0].Status != OpInterrupted || ops[0].Step != "attempt" {
				t.Fatalf("recoveries %+v", ops)
			}

			if events := f.recoveryEvents(); !slices.Equal(codes(events),
				append([]string{EventRouteFaulted}, recoveryCodes(OpRunning, OpRunning, OpInterrupted)...)) {
				t.Fatalf("events %+v", events)
			}

			want := []string{"release: RevokeEgressLease", "release: DeleteLab " + testNamespace, "attempt: CreateLab",
				"attempt: ConnectTunnel"}
			if got := f.recorded(); !slices.Equal(got, want) {
				t.Fatalf("lab changes %v, want %v", got, want)
			}

			// What the stop leaves: the attempt's lab, bound, with no lease and no hold, and no helper call
			// made since.
			f.rt.mu.Lock()
			prepared := f.rt.prepared
			f.rt.mu.Unlock()

			namespace, state := f.rt.lab()
			if namespace != recoveredNamespace || state != c.state || prepared != nil ||
				f.boundNamespace(t) != recoveredNamespace || len(f.holds(t)) != 0 {
				t.Fatalf("left: lab %s %s, lease %+v, bound %q, holds %+v", namespace, state, prepared, f.boundNamespace(t),
					f.holds(t))
			}

			if calls, _ := f.rt.recorded(mark); len(calls) != 0 {
				t.Fatalf("calls since the stop: %v", calls)
			}

			// From here on through labops sessions, as the app's operations.
			f.engine.open = f.engine.openSession

			f.requireRoute(t, RouteAttention, recoveredNamespace, c.state)

			connect := OperationRequest{Kind: OpConnect, ProfileID: f.profileID, RuntimeID: testRuntime}

			mark = f.rt.mark()
			if got := f.submit(t, connect); got.Status != OpFailed || got.ErrorCode != labruntime.CodeLabExists ||
				got.Step != "create_lab" {
				t.Fatalf("connect with the lab left: %+v", got)
			}

			if calls, _ := f.rt.recorded(mark); slices.ContainsFunc(calls, func(call string) bool {
				return slices.Contains(labChanges, strings.Fields(call)[0])
			}) {
				t.Fatalf("the refused connect changed the lab: %v", calls)
			}

			f.requireRoute(t, RouteAttention, recoveredNamespace, c.state)

			mark = f.rt.mark()
			if got := f.submit(t, OperationRequest{Kind: OpDisconnect, ProfileID: f.profileID}); got.Status != OpSucceeded {
				t.Fatalf("disconnect: %+v", got)
			}

			if calls, _ := f.rt.recorded(mark); !slices.Equal(calls, []string{"DeleteLab " + recoveredNamespace}) {
				t.Fatalf("disconnect calls %v", calls)
			}

			if namespace, _ := f.rt.lab(); namespace != "" || f.boundNamespace(t) != "" || len(f.holds(t)) != 0 {
				t.Fatalf("after the disconnect: lab %q, bound %q, holds %+v", namespace, f.boundNamespace(t), f.holds(t))
			}

			f.requireRoute(t, RouteDisconnected, "", "")

			if got := f.submit(t, connect); got.Status != OpSucceeded {
				skipIfClockStepped(t, f.began, got.ErrorCode+" "+f.logged.String())
				t.Fatalf("connect after the disconnect: %+v", got)
			}

			if holds := f.holds(t); len(holds) != 1 || holds[0].Owner.Namespace != "egresslab-lab-0000000000000003" {
				t.Fatalf("holds after the connect %+v", holds)
			}
		})
	}
}
