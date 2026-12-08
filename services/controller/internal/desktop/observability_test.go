package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/desktop/telemetry"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

var observedAt = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func codes(events []Event) []string {
	out := []string{}
	for _, e := range events {
		out = append(out, e.Code)
	}

	return out
}

func TestEventLogIsBounded(t *testing.T) {
	l := newEventLog(time.Now)

	for i := range eventCapacity + 10 {
		l.emit(LevelInfo, fmt.Sprint("test.", i), Event{})
	}

	view := l.since(0)
	if !view.Truncated || len(view.Items) != eventCapacity || view.Items[0].ID != "11" || view.LastID != eventCapacity+10 {
		t.Fatalf("truncated %v, %d items from %s, last %d", view.Truncated, len(view.Items), view.Items[0].ID, view.LastID)
	}

	last, before := fmt.Sprint("test.", eventCapacity+9), fmt.Sprint("test.", eventCapacity+8)

	if view := l.since(view.LastID - 2); view.Truncated || !slices.Equal(codes(view.Items), []string{before, last}) {
		t.Fatalf("%+v", view)
	}

	if recent := l.recent(2); !slices.Equal(codes(recent), []string{last, before}) {
		t.Fatalf("%v", codes(recent))
	}

	if status := l.status(); status.Kept != eventCapacity || status.Dropped != 10 {
		t.Fatalf("%+v", status)
	}

	if view := l.since(math.MaxUint64); view.Truncated || len(view.Items) != 0 {
		t.Fatalf("after the largest ID: %+v", view)
	}

	var none *eventLog
	none.emit(LevelInfo, "ignored", Event{})
}

func TestTheLargestEventReadFitsTheIPCReply(t *testing.T) {
	const ipcReply = 1 << 20 // control's maxDesktopReply

	l := newEventLog(time.Now)
	l.next = math.MaxUint64 - 2*eventCapacity

	for range eventCapacity {
		l.emit(LevelWarning, "operation."+string(OpStartProfile)+"."+string(OpInterrupted), Event{
			ProfileID: "profile_" + strings.Repeat("f", 16), RuntimeID: "runtime_" + strings.Repeat("f", 32),
			EndpointID: "proxy_" + strings.Repeat("f", 16), OperationID: "op_" + strings.Repeat("f", 32),
			ReservationID: "reservation_" + strings.Repeat("f", 32), ErrorCode: labops.CodeReservationUnavailable,
		})
	}

	body, err := json.Marshal(l.since(0))
	if err != nil {
		t.Fatal(err)
	}

	if len(body) >= ipcReply-1024 {
		t.Fatalf("%d bytes", len(body))
	}

	t.Logf("%d events, %d bytes", eventCapacity, len(body))
}

func readyRoute(profileID, hold, ip string) ProfileRoute {
	return ProfileRoute{ProfileID: profileID, RuntimeID: testRuntime, Namespace: testNamespace, LabState: control.LabTunnelConfigured,
		ReservationID: hold, EgressIPv4: ip, LeasePrepared: true, MonitorHealthy: true, State: RouteReady}
}

func hold(id, profileID, ip string) ReservedIP {
	return ReservedIP{ID: id, ProfileID: profileID, RuntimeID: testRuntime, Namespace: testNamespace, EgressIPv4: ip,
		ReservedAt: observedAt.Add(-time.Hour), ProbedAt: observedAt.Add(-time.Hour - time.Minute)}
}

func snapshotAt(at time.Time, routes []ProfileRoute, holds []ReservedIP) Snapshot {
	return Snapshot{ObservedAt: &at, Routes: routes, Reservations: holds}
}

// The observer reads every 30 s: only a change is recorded.
func TestEventsAreRecordedOnChange(t *testing.T) {
	l := newEventLog(time.Now)

	o := &runtimeObserver{now: time.Now, events: l}
	online := RuntimeSnapshot{Runtimes: []RuntimeObservation{{ID: testRuntime, Status: RuntimeOnline}}}
	o.store(online)
	o.store(online)

	// An unreadable state has no runtimes: the next read is compared with the last that had them.
	o.store(RuntimeSnapshot{Runtimes: []RuntimeObservation{}, ErrorCode: control.CodeRuntimeStateUnavailable})
	o.store(online)
	o.store(RuntimeSnapshot{Runtimes: []RuntimeObservation{{ID: testRuntime, Status: RuntimeUnreachable}}})

	m := &Manager{events: l}

	first := snapshotAt(observedAt, []ProfileRoute{readyRoute(testProfile, testHold, "192.0.2.1")}, []ReservedIP{hold(testHold, testProfile, "192.0.2.1")})
	m.observed(first)
	m.observed(first)

	attention := readyRoute(testProfile, "", "")
	attention.State = RouteAttention
	m.observed(snapshotAt(observedAt.Add(time.Minute), []ProfileRoute{attention}, []ReservedIP{}))

	// A snapshot that could not read the journal says nothing about holds: the next one that does is
	// compared with the last that did.
	unread := snapshotAt(observedAt.Add(2*time.Minute), []ProfileRoute{attention}, []ReservedIP{})
	unread.JournalErrorCode = "JOURNAL_UNAVAILABLE"
	m.observed(unread)
	m.observed(first)

	// One that could not read the bindings has no routes: the next is compared with the last that did.
	unbound := snapshotAt(observedAt.Add(3*time.Minute), []ProfileRoute{}, []ReservedIP{hold(testHold, testProfile, "192.0.2.1")})
	unbound.ErrorCode = control.CodeRuntimeStateUnavailable
	m.observed(unbound)
	m.observed(first)

	got := codes(l.since(0).Items)
	want := []string{"runtime.online", "runtime.unreachable", "route.ready", "route.attention", EventReservationRemoved,
		"route.ready", EventReservationAdded}

	if !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}

	if e := l.since(0).Items[1]; e.Level != LevelWarning || e.RuntimeID != testRuntime {
		t.Fatalf("%+v", e)
	}
}

func TestRouteEventsSkipAFirstDisconnectedRoute(t *testing.T) {
	l := newEventLog(time.Now)

	idle := readyRoute(testProfile, "", "")
	idle.State = RouteDisconnected
	l.routes(Snapshot{}, snapshotAt(observedAt, []ProfileRoute{idle}, nil))

	ready := readyRoute(testProfile, testHold, "192.0.2.1")
	l.routes(snapshotAt(observedAt, []ProfileRoute{idle}, nil), snapshotAt(observedAt.Add(time.Minute), []ProfileRoute{ready}, nil))
	l.routes(snapshotAt(observedAt, []ProfileRoute{ready}, nil), snapshotAt(observedAt.Add(2*time.Minute), []ProfileRoute{idle}, nil))

	if got := codes(l.since(0).Items); !slices.Equal(got, []string{"route.ready", "route.disconnected"}) {
		t.Fatalf("%v", got)
	}
}

func TestOperationEvents(t *testing.T) {
	l := newEventLog(time.Now)

	l.operation(Operation{ID: "op1", Kind: OpConnect, Status: OpRunning, ProfileID: testProfile})
	l.operation(Operation{ID: "op1", Kind: OpConnect, Status: OpFailed, ProfileID: testProfile, ErrorCode: "LAB_BUSY"})

	items := l.since(0).Items
	if !slices.Equal(codes(items), []string{"operation.connect_profile.running", "operation.connect_profile.failed"}) ||
		items[1].Level != LevelError || items[1].ErrorCode != "LAB_BUSY" || items[1].OperationID != "op1" {
		t.Fatalf("%+v", items)
	}
}

// Each start is a listener of its own: a restarted endpoint's counters are a new series.
func TestServedListenersAreReadAndRecorded(t *testing.T) {
	r := newEndpointRegistry()
	r.events = newEventLog(time.Now)

	endpoint := control.ProxyEndpoint{ID: endpointA, Name: "A", ProfileID: testProfile, Protocol: "socks5"}

	start := func() *fakeListener {
		if err := r.claim(endpoint); err != nil {
			t.Fatal(err)
		}

		live := testLive(endpointA, testHold)
		live.Plan.RuntimeID = testRuntime

		if _, _, err := r.join(live, nil); err != nil {
			t.Fatal(err)
		}

		listener := &fakeListener{reservationID: testHold, ended: make(chan error, 1)}
		r.serve(endpointA, meteredListener{listener}, time.Now())

		return listener
	}

	start()

	at, readings := r.readings(func() time.Time { return observedAt })
	if !at.Equal(observedAt) || len(readings) != 1 || readings[0].RuntimeID != testRuntime || readings[0].BytesReceived != 20 ||
		!strings.HasPrefix(readings[0].ListenerID, "lst_") {
		t.Fatalf("%v %+v", at, readings)
	}

	first := readings[0].ListenerID

	// Its route gone, as while its listener ends and its record is removed, it keeps its runtime.
	r.leave(testProfile, endpointA)

	if _, readings := r.readings(time.Now); len(readings) != 1 || readings[0].RuntimeID != testRuntime {
		t.Fatalf("leaving: %+v", readings)
	}

	if err := r.stopAll([]string{endpointA}, time.Second); err != nil {
		t.Fatal(err)
	}

	if _, readings := r.readings(time.Now); len(readings) != 0 {
		t.Fatalf("stopped: %+v", readings)
	}

	listener := start()

	if _, readings := r.readings(time.Now); len(readings) != 1 || readings[0].ListenerID == first {
		t.Fatalf("restarted: %+v", readings)
	}

	// A recovery replaced its hold: its end names the new one.
	const replacedHold = "reservation_00000000000000000000000000000002"

	replaced := testLive(endpointA, replacedHold)
	replaced.Plan.RuntimeID = testRuntime
	r.publish(r.profiles[testProfile], map[string]*labops.EndpointLive{endpointA: replaced})

	listener.ended <- errors.New("broken")

	deadline := time.Now().Add(5 * time.Second)
	for r.active(endpointA) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	got := codes(r.events.since(0).Items)
	if !slices.Equal(got, []string{EventEndpointStarted, EventEndpointStopped, EventEndpointStarted, EventEndpointFailed}) {
		t.Fatalf("%v", got)
	}

	if e := r.events.since(0).Items[0]; e.EndpointID != endpointA || e.RuntimeID != testRuntime || e.ReservationID != testHold {
		t.Fatalf("%+v", e)
	}

	if e := r.events.since(0).Items[3]; e.RuntimeID != testRuntime || e.ReservationID != replacedHold || e.ErrorCode == "" {
		t.Fatalf("%+v", e)
	}
}

func TestIPHistoryAndStatus(t *testing.T) {
	h := &ipHistory{}

	first := snapshotAt(observedAt, []ProfileRoute{readyRoute(testProfile, testHold, "192.0.2.1")}, []ReservedIP{hold(testHold, testProfile, "192.0.2.1")})
	h.routes(Snapshot{}, first)

	const nextHold = "reservation_00000000000000000000000000000002"

	second := snapshotAt(observedAt.Add(time.Minute), []ProfileRoute{readyRoute(testProfile, nextHold, "192.0.2.2")},
		[]ReservedIP{hold(nextHold, testProfile, "192.0.2.2")})
	h.routes(first, second)

	h.check(IPHistoryEntry{At: observedAt.Add(2 * time.Minute), Kind: IPCheckMatched, ProfileID: testProfile, ReservationID: nextHold,
		EndpointID: endpointA, EgressIPv4: "192.0.2.2"})

	history := h.list()

	kinds := []string{}
	for _, e := range history {
		kinds = append(kinds, e.Kind+" "+e.EgressIPv4)
	}

	// Newest first; the second hold was reserved an hour before it was seen.
	if !slices.Equal(kinds, []string{"check_matched 192.0.2.2", "released 192.0.2.1", "reserved 192.0.2.1", "reserved 192.0.2.2"}) {
		t.Fatalf("%v", kinds)
	}

	endpoints := EndpointView{Items: []EndpointStatus{{EndpointID: endpointA, ProfileID: testProfile, State: EndpointReady, ReservationID: nextHold}}}

	view := ipStatusView(second, endpoints, history)
	if len(view.Items) != 1 {
		t.Fatalf("%+v", view)
	}

	item := view.Items[0]
	if item.RouteState != RouteReady || !item.MonitorHealthy || !slices.Equal(item.EndpointIDs, []string{endpointA}) ||
		item.LastCheck == nil || item.LastCheck.Kind != IPCheckMatched || !item.ProbedAt.Before(item.ReservedAt) {
		t.Fatalf("%+v", item)
	}
}

func TestConnectionChecksAreKept(t *testing.T) {
	f := newCheckFixture(t)
	f.engine.ips = &ipHistory{}

	if _, err := f.check(); err != nil {
		t.Fatal(err)
	}

	f.answer.Store("192.0.2.11")

	if _, err := f.check(); code(err) != CodeEgressMismatch {
		t.Fatal(err)
	}

	history := f.engine.ips.list()
	if len(history) != 2 || history[0].Kind != IPCheckMismatch || history[0].EgressIPv4 != checkedIPv4 ||
		history[1].Kind != IPCheckMatched || history[1].ReservationID != testHold || history[1].ProfileID != f.profileID {
		t.Fatalf("%+v", history)
	}

	// The address a mismatch answered is not kept.
	if strings.Contains(fmt.Sprint(history), "192.0.2.11") {
		t.Fatalf("%+v", history)
	}
}

const (
	profileA  = "profile_000000000000000a"
	profileB  = "profile_000000000000000b"
	endpointC = "proxy_000000000000000c"
	holdA     = "reservation_0000000000000000000000000000000a"
	holdB     = "reservation_0000000000000000000000000000000b"
)

// Two profiles on one runtime, each with its own hold: three endpoints, two on A and one on B.
func twoProfiles() ([]profileName, EndpointView, Snapshot, RuntimeSnapshot) {
	profiles := []profileName{{id: profileA, name: "Profile A"}, {id: profileB, name: "Profile B"}}

	routeA := readyRoute(profileA, holdA, "192.0.2.1")
	routeB := readyRoute(profileB, holdB, "192.0.2.2")
	routeB.Namespace = "egresslab-lab-0000000000000002"

	endpoints := EndpointView{Items: []EndpointStatus{
		{EndpointID: endpointA, Name: "Browser A", ProfileID: profileA, Protocol: "socks5", ListenHost: "127.0.0.1", Port: 1080,
			State: EndpointReady, ReservationID: holdA},
		{EndpointID: endpointB, Name: "Browser B", ProfileID: profileA, Protocol: "http-connect", ListenHost: "127.0.0.1", Port: 8080,
			State: EndpointStopped},
		{EndpointID: endpointC, Name: "HTTP Proxy", ProfileID: profileB, Protocol: "http-connect", ListenHost: "127.0.0.1", Port: 8081,
			State: EndpointFaulted, ErrorCode: CodeListenerLost},
	}}

	snapshot := snapshotAt(observedAt, []ProfileRoute{routeA, routeB},
		[]ReservedIP{hold(holdA, profileA, "192.0.2.1"), hold(holdB, profileB, "192.0.2.2")})

	runtimes := RuntimeSnapshot{ObservedAt: &observedAt, Runtimes: []RuntimeObservation{{ID: testRuntime, Provider: "wsl",
		Target: "Ubuntu-22.04", Status: RuntimeOnline}}}

	return profiles, endpoints, snapshot, runtimes
}

func TestTopologySharesTheRuntimeNotTheHold(t *testing.T) {
	view := topologyView(twoProfiles())

	kinds := map[string]int{}
	for _, n := range view.Nodes {
		kinds[n.Kind]++
	}

	if kinds[NodeEndpoint] != 3 || kinds[NodeProfile] != 2 || kinds[NodeRuntime] != 1 || kinds[NodeTunnel] != 2 || kinds[NodeExitIP] != 2 ||
		len(view.Nodes) != 10 {
		t.Fatalf("%v", kinds)
	}

	edges := []string{}
	for _, e := range view.Edges {
		edges = append(edges, e.From+" > "+e.To+" "+e.Health)
	}

	slices.Sort(edges)

	want := []string{
		"endpoint:" + endpointA + " > profile:" + profileA + " ok",
		"endpoint:" + endpointB + " > profile:" + profileA + " idle",
		"endpoint:" + endpointC + " > profile:" + profileB + " crit",
		"profile:" + profileA + " > runtime:" + testRuntime + " ok",
		"profile:" + profileB + " > runtime:" + testRuntime + " ok",
		"runtime:" + testRuntime + " > tunnel:" + profileA + " ok",
		"runtime:" + testRuntime + " > tunnel:" + profileB + " ok",
		"tunnel:" + profileA + " > exit_ip:" + holdA + " ok",
		"tunnel:" + profileB + " > exit_ip:" + holdB + " ok",
	}
	slices.Sort(want)

	if !slices.Equal(edges, want) {
		t.Fatalf("%v", edges)
	}
}

// A node carries the error code of the read its state comes from: the route's or the endpoint's.
func TestTopologyNodesCarryTheirErrorCodes(t *testing.T) {
	profiles, endpoints, snapshot, runtimes := twoProfiles()
	snapshot.Routes[1].State, snapshot.Routes[1].ErrorCode = RouteUnknown, labruntime.CodeLabBusy

	codes := map[string]string{}
	for _, n := range topologyView(profiles, endpoints, snapshot, runtimes).Nodes {
		codes[n.ID] = n.ErrorCode
	}

	want := map[string]string{
		"endpoint:" + endpointA:  "",
		"endpoint:" + endpointB:  "",
		"endpoint:" + endpointC:  CodeListenerLost,
		"profile:" + profileA:    "",
		"profile:" + profileB:    labruntime.CodeLabBusy,
		"runtime:" + testRuntime: "",
		"tunnel:" + profileA:     "",
		"tunnel:" + profileB:     labruntime.CodeLabBusy,
		"exit_ip:" + holdA:       "",
		"exit_ip:" + holdB:       labruntime.CodeLabBusy,
	}

	if !maps.Equal(codes, want) {
		t.Fatalf("%v", codes)
	}
}

func TestTopologyOfAnUntrustedBinding(t *testing.T) {
	profiles, endpoints, snapshot, _ := twoProfiles()

	runtimeOf := func(runtimes RuntimeSnapshot) TopologyNode {
		view := topologyView(profiles, endpoints, snapshot, runtimes)

		i := slices.IndexFunc(view.Nodes, func(n TopologyNode) bool { return n.Kind == NodeRuntime })
		if i < 0 {
			t.Fatalf("%+v", view.Nodes)
		}

		return view.Nodes[i]
	}

	read := observedAt
	if n := runtimeOf(RuntimeSnapshot{ObservedAt: &read, Runtimes: []RuntimeObservation{}}); n.State != RuntimeUntrusted || n.Health != HealthCrit {
		t.Fatalf("untrusted: %+v", n)
	}

	// Not read yet, or not readable: nothing says it is untrusted.
	for _, runtimes := range []RuntimeSnapshot{{}, {ObservedAt: &read, ErrorCode: control.CodeRuntimeStateUnavailable}} {
		if n := runtimeOf(runtimes); n.State != RuntimeUnknown || n.Health != HealthIdle {
			t.Fatalf("unread: %+v", n)
		}
	}
}

func TestDashboardCountsAndIncidents(t *testing.T) {
	profiles, endpoints, snapshot, runtimes := twoProfiles()

	snapshot.Routes[1].State = RouteAttention
	runtimes.Runtimes = append(runtimes.Runtimes, RuntimeObservation{ID: "runtime_2", Status: RuntimeUnreachable})

	view := dashboardView(profiles, endpoints, snapshot, runtimes, nil, telemetry.Totals{}, []Event{})

	if view.Runtimes != (Count{Total: 2, Healthy: 1, Problem: 1}) || view.Profiles != (Count{Total: 2, Healthy: 1, Problem: 1}) ||
		view.Tunnels != (Count{Total: 2, Healthy: 1, Problem: 1}) || view.Endpoints != (Count{Total: 3, Healthy: 1, Problem: 1}) ||
		view.ExitIPs != (Count{Total: 2, Healthy: 1, Problem: 1}) {
		t.Fatalf("%+v", view)
	}

	got := []string{}
	for _, i := range view.Incidents {
		got = append(got, i.Level+" "+i.Code)
	}

	if !slices.Equal(got, []string{"warning runtime.unreachable", "warning route.attention", "error endpoint.faulted"}) {
		t.Fatalf("%v", got)
	}
}

func observedHandler(t *testing.T, obs *observability) http.Handler {
	t.Helper()

	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	return newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), testEndpointAccess(t), testTargets(), obs,
		http.NotFoundHandler())
}

func TestObservabilityRoutes(t *testing.T) {
	var round int64

	obs := &observability{events: newEventLog(time.Now), ips: &ipHistory{}, startedAt: observedAt, interval: time.Second}
	obs.collector = telemetry.NewCollector(func() (time.Time, []telemetry.Reading) {
		round++
		return observedAt.Add(time.Duration(round) * time.Second), []telemetry.Reading{{ListenerID: "lst_1", EndpointID: endpointA,
			ProfileID: testProfile, Protocol: "socks5", Counters: telemetry.Counters{BytesSent: round * 10, BytesReceived: round * 100}}}
	}, time.Second)
	obs.collector.Sample()
	obs.collector.Sample()
	obs.events.emit(LevelInfo, EventControllerStarted, Event{})

	h := observedHandler(t, obs)

	var metrics MetricsView
	if rec := serve(t, h, http.MethodGet, "/metrics", ""); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &metrics) != nil ||
		len(metrics.Items) != 1 || metrics.Items[0].Rate == nil || metrics.Items[0].Rate.Download != 100 || metrics.Totals.BytesReceived != 200 {
		t.Fatalf("metrics: %d %s", rec.Code, rec.Body)
	}

	for _, path := range []string{"/metrics/history", "/metrics/history?range=hour", "/metrics/history?range=day"} {
		var history MetricsHistoryView
		if rec := serve(t, h, http.MethodGet, path, ""); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &history) != nil ||
			len(history.Series) != 1 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}

	for _, path := range []string{"/metrics/history?range=week", "/events?after=x"} {
		if rec := serve(t, h, http.MethodGet, path, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}

	var events EventsView
	if rec := serve(t, h, http.MethodGet, "/events?after=0", ""); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &events) != nil ||
		len(events.Items) != 1 || events.Items[0].Code != EventControllerStarted {
		t.Fatalf("events: %d %s", rec.Code, rec.Body)
	}

	for _, path := range []string{"/dashboard", "/topology", "/ip-status", "/diagnostics"} {
		if rec := serve(t, h, http.MethodGet, path, ""); rec.Code != http.StatusOK || !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}

	var diagnostics DiagnosticsView
	if rec := serve(t, h, http.MethodGet, "/diagnostics", ""); json.Unmarshal(rec.Body.Bytes(), &diagnostics) != nil ||
		diagnostics.Collector.Rounds != 2 || diagnostics.Collector.IntervalMS != 1000 || diagnostics.Events.Kept != 1 ||
		!diagnostics.Controller.StartedAt.Equal(observedAt) {
		t.Fatalf("diagnostics: %s", rec.Body)
	}
}

func TestObservabilityRoutesWithoutParts(t *testing.T) {
	h := observedHandler(t, nil)

	for _, path := range []string{"/metrics", "/metrics/history", "/events", "/dashboard", "/topology", "/ip-status", "/diagnostics"} {
		rec := serve(t, h, http.MethodGet, path, "")
		if rec.Code != http.StatusOK || !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}

		if strings.Contains(rec.Body.String(), "null") {
			t.Fatalf("%s: a list reads null: %s", path, rec.Body)
		}
	}
}

func TestRecoveryEvents(t *testing.T) {
	f := newRecoveryFixture(t)
	f.engine.endpoints.events = newEventLog(time.Now)
	f.serve(t, endpointA, holdOne)

	lock, err := control.LockProfileRecovery(t.TempDir(), testProfile)
	if err != nil {
		t.Fatal(err)
	}

	watched := make(chan struct{}, 4)
	faults := 1

	run := supervision{
		watch: func(ctx context.Context, plan labops.EndpointPlan) error {
			watched <- struct{}{}

			if faults > 0 {
				faults--
				return labops.ErrRouteFaulted
			}

			<-ctx.Done()

			return ctx.Err()
		},
		recover: func(ctx context.Context, faulted map[string]*labops.EndpointLive, budget *labops.RecoveryBudget) error {
			next := map[string]*labops.EndpointLive{}
			for id := range faulted {
				next[id] = testLive(id, holdOne+"-next")
			}

			f.engine.endpoints.publish(f.profile, next)

			return nil
		},
	}

	f.engine.startSupervisor(f.profile, labops.RecoveryPolicy{Enabled: true, MaxAttempts: 3}, run, lock)

	<-watched
	<-watched

	t.Cleanup(func() { _ = f.engine.endpoints.stopAll([]string{endpointA}, time.Second) })

	got := f.engine.endpoints.events.since(0).Items[1:] // after the endpoint's start
	if !slices.Equal(codes(got), []string{EventRouteFaulted, EventRouteReplaced}) || got[1].ReservationID != holdOne+"-next" {
		t.Fatalf("%+v", got)
	}
}
