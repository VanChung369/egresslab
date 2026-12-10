package desktop

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/desktop/telemetry"
)

func serve(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(method, "http://127.0.0.1/api/v1"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()

	var reply struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}

	return reply.Error.Code
}

func TestOperationRoutes(t *testing.T) {
	blocked, release := blocker()
	engine := &fakeEngine{connect: func(ctx context.Context, step Step) (string, error) {
		<-blocked
		return "", nil
	}}

	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), engine, gate, time.Now, nil)
	t.Cleanup(func() {
		release()
		m.Wait()
	})
	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), testEndpointAccess(t), testTargets(), nil, http.NotFoundHandler())

	connect := `{"kind":"connect_profile","profile_id":"` + testProfile + `","runtime_id":"` + testRuntime + `"}`

	for _, body := range []string{
		`{"kind":"connect_profile","profile_id":"` + testProfile + `","runtime_id":"` + testRuntime + `","namespace":"x"}`,
		`{"kind":"connect_profile","profile_id":"` + testProfile + `","runtime_id":"` + testRuntime + `","target":"x"}`,
		`{"kind":"run","args":["sh"]}`,
		connect + `{}`,
		`[]`,
	} {
		if rec := serve(t, h, http.MethodPost, "/operations", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/operations", strings.NewReader(connect))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("without a JSON content type: %d", rec.Code)
	}

	rec = serve(t, h, http.MethodPost, "/operations", connect)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit: %d %s", rec.Code, rec.Body)
	}

	var op Operation
	if err := json.Unmarshal(rec.Body.Bytes(), &op); err != nil || !control.ValidDesktopOperationID(op.ID) {
		t.Fatalf("operation %+v: %v", op, err)
	}

	if rec := serve(t, h, http.MethodPost, "/operations", connect); rec.Code != http.StatusConflict || errorCode(t, rec) != CodeOperationActive {
		t.Fatalf("second submit: %d %s", rec.Code, rec.Body)
	}

	// The engine is still blocked: reads answer from memory.
	start := time.Now()
	for _, path := range []string{"/operations", "/operations/" + op.ID, "/routes", "/runtime-status"} {
		if rec := serve(t, h, http.MethodGet, path, ""); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}

	if time.Since(start) > time.Second {
		t.Fatal("reads waited for the operation")
	}

	for _, path := range []string{"/operations/op_00000000000000000000000000000000", "/operations/x"} {
		if rec := serve(t, h, http.MethodGet, path, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}

	release()
	m.Wait()

	rec = serve(t, h, http.MethodGet, "/operations/"+op.ID, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &op); err != nil || op.Status != OpSucceeded {
		t.Fatalf("finished: %+v %v", op, err)
	}
}

// The desktop IPC passes the new routes on, and nothing else of them.
func TestOperationsThroughDesktopIPC(t *testing.T) {
	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), testEndpointAccess(t), testTargets(), nil, http.NotFoundHandler())

	lines := []string{
		`{"method":"POST","path":"/operations","body":{"kind":"disconnect_profile","profile_id":"` + testProfile + `"}}`,
		`{"method":"GET","path":"/operations","body":null}`,
		`{"method":"GET","path":"/runtime-status","body":null}`,
		`{"method":"GET","path":"/operations/op_x","body":null}`,
		`{"method":"DELETE","path":"/operations/op_00000000000000000000000000000000","body":null}`,
		`{"method":"PUT","path":"/operations","body":null}`,
	}

	want := []int{http.StatusAccepted, http.StatusOK, http.StatusOK, http.StatusForbidden, http.StatusForbidden, http.StatusForbidden}

	for i, reply := range ipcExchange(t, h, lines...) {
		if reply.Status != want[i] {
			t.Errorf("%s: %d", lines[i], reply.Status)
		}
	}
}

func TestRepeatedBodyKeyRefusesOnlyItsRequest(t *testing.T) {
	gate := &sync.Mutex{}
	engine := &fakeEngine{}
	m := NewManager(t.TempDir(), engine, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), testEndpointAccess(t), testTargets(), nil, http.NotFoundHandler())

	replies := ipcExchange(t, h,
		`{"method":"POST","path":"/operations","body":{"kind":"disconnect_profile","profile_id":"`+testProfile+`","Kind":"connect"}}`,
		`{"method":"GET","path":"/operations","body":null}`,
	)

	if replies[0].Status != http.StatusBadRequest || !strings.Contains(string(replies[0].Body), CodeInvalidRequest) ||
		replies[1].Status != http.StatusOK {
		t.Fatalf("replies %d %s, %d", replies[0].Status, replies[0].Body, replies[1].Status)
	}
	if ops, err := m.Operations(); err != nil || len(ops) != 0 {
		t.Fatalf("a refused request was submitted: %+v, %v", ops, err)
	}

	r := httptest.NewRequest(http.MethodPut, "/api/v1/profiles/"+testProfile+"/recovery",
		strings.NewReader(`{"enabled":false,"same_ip":true,"max_attempts":3,"Enabled":true}`))
	r.Header.Set("Content-Type", "application/json")
	if policy, err := decodePolicy(r); err == nil {
		t.Fatalf("a policy with a repeated key decoded as %+v", policy)
	}
}

// ipcExchange sends each line once the one before it is answered, as the app's awaited calls do.
// A line is a request without version or ID.
func ipcExchange(t *testing.T, h http.Handler, lines ...string) []control.DesktopResponse {
	t.Helper()

	input, send := io.Pipe()
	answers, output := io.Pipe()
	served := make(chan error, 1)

	go func() {
		served <- control.ServeDesktopIPC(input, output, h)
		output.Close()
	}()

	decoder := json.NewDecoder(answers)
	replies := make([]control.DesktopResponse, len(lines))

	for i, line := range lines {
		var request control.DesktopRequest
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatalf("%s: %v", line, err)
		}

		request.Version, request.ID = 2, uint64(i+1)
		framed, _ := json.Marshal(request)

		if _, err := send.Write(append(framed, '\n')); err != nil {
			t.Fatal(err)
		}

		if err := decoder.Decode(&replies[i]); err != nil || replies[i].ID != request.ID {
			t.Fatalf("%s: %+v %v", line, replies[i], err)
		}
	}

	send.Close()

	if err := <-served; err != nil {
		t.Fatal(err)
	}

	return replies
}

// Through the desktop IPC, each part of the snapshot is what its own route answers there, a failing
// one included; the snapshot takes no other method and no query.
func TestShellSnapshotThroughDesktopIPC(t *testing.T) {
	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	access := testEndpointAccess(t)

	store, err := control.NewStore(filepath.Join(access.dataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	access.profiles = store

	profile, err := store.CreateProfile("Test")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.CreateEndpoint("Local", "socks5", profile.ID, 1080); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(access.dataDir, control.RuntimeStateFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	base := control.DesktopProfileHandler(store, control.DesktopRuntimeHandler(access.dataDir, (&control.API{Store: store}).Handler()), nil)
	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), nil, base)

	request := func(method, path string) string {
		return `{"method":"` + method + `","path":"` + path + `","body":null}`
	}

	lines := []string{request(http.MethodGet, "/shell-snapshot")}
	for _, part := range shellParts {
		lines = append(lines, request(http.MethodGet, part.path))
	}

	lines = append(lines, request(http.MethodPost, "/shell-snapshot"), request(http.MethodGet, "/shell-snapshot?limit=1&offset=0"))

	replies := ipcExchange(t, h, lines...)

	var snapshot struct {
		Parts map[string]shellPart `json:"parts"`
	}

	if err := json.Unmarshal(replies[0].Body, &snapshot); err != nil || replies[0].Status != http.StatusOK ||
		len(snapshot.Parts) != len(shellParts) {
		t.Fatalf("snapshot: %d %s", replies[0].Status, replies[0].Body)
	}

	compact := func(raw []byte) string {
		var b bytes.Buffer
		if err := json.Compact(&b, raw); err != nil {
			t.Fatal(err)
		}

		return b.String()
	}

	for i, part := range shellParts {
		got, own := snapshot.Parts[part.name], replies[i+1]
		if got.Status != own.Status || compact(got.Body) != compact(own.Body) {
			t.Errorf("%s: %d %s, its route %d %s", part.name, got.Status, got.Body, own.Status, own.Body)
		}
	}

	// The app names the parts too (state/shell.ts): a renamed or swapped one must fail here.
	pinned := map[string]string{
		"runtime_config": "/runtime-config", "runtime_status": "/runtime-status", "profiles": "/profiles?limit=200&offset=0",
		"routes": "/routes", "endpoint_status": "/endpoint-status", "operations": "/operations",
	}

	for _, part := range shellParts {
		if pinned[part.name] != part.path {
			t.Errorf("part %s reads %s", part.name, part.path)
		}
	}

	if len(pinned) != len(shellParts) || !strings.Contains(string(snapshot.Parts["routes"].Body), `"tunnels"`) ||
		!strings.Contains(string(snapshot.Parts["operations"].Body), `"items"`) {
		t.Fatalf("parts: %s", replies[0].Body)
	}

	if snapshot.Parts["runtime_config"].Status != http.StatusServiceUnavailable ||
		!strings.Contains(string(snapshot.Parts["profiles"].Body), profile.ID) ||
		!strings.Contains(string(snapshot.Parts["endpoint_status"].Body), `"name":"Local"`) {
		t.Fatalf("parts: %s", replies[0].Body)
	}

	for _, refused := range replies[len(shellParts)+1:] {
		if refused.Status != http.StatusForbidden {
			t.Errorf("refused: %d %s", refused.Status, refused.Body)
		}
	}
}

func TestShellPartOf(t *testing.T) {
	for _, c := range []struct {
		body   string
		status int
		want   string
		kept   bool
	}{
		{"{\"items\":[]}\n", http.StatusOK, "{\"items\":[]}\n", true},
		{"", http.StatusNoContent, "null", true},
		{"404 page not found\n", http.StatusNotFound, "", false},
	} {
		reply := httptest.NewRecorder()
		reply.WriteHeader(c.status)
		_, _ = reply.WriteString(c.body)

		part, kept := shellPartOf(reply)
		if kept != c.kept || (kept && (part.Status != c.status || string(part.Body) != c.want)) {
			t.Errorf("%q: %+v %v", c.body, part, kept)
		}
	}
}

// Requests sent together, as the app's polls and a page's actions are: each is answered once, as it
// would be alone. Run with -race.
func TestDesktopIPCRequestsTogether(t *testing.T) {
	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	access := testEndpointAccess(t)
	access.policies = newRecoveryPolicies(access.dataDir)

	store, err := control.NewStore(filepath.Join(access.dataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	access.profiles = store

	profile, err := store.CreateProfile("Test")
	if err != nil {
		t.Fatal(err)
	}

	gone, err := store.CreateEndpoint("Gone", "socks5", profile.ID, 1080)
	if err != nil {
		t.Fatal(err)
	}

	obs := &observability{events: newEventLog(time.Now), ips: &ipHistory{}, startedAt: time.Now().UTC(), interval: time.Second}

	// Sampling throughout, as in the app, so the telemetry reads overlap its writes.
	var round atomic.Int64
	obs.collector = telemetry.NewCollector(func() (time.Time, []telemetry.Reading) {
		n := round.Add(1)
		return time.Now(), []telemetry.Reading{{ListenerID: "lst_1", EndpointID: gone.ID, ProfileID: profile.ID,
			Protocol: "socks5", Counters: telemetry.Counters{BytesSent: n * 10, BytesReceived: n * 100}}}
	}, time.Millisecond)

	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	go obs.collector.Run(ctx)

	base := control.DesktopProfileHandler(store, control.DesktopRuntimeHandler(access.dataDir, (&control.API{Store: store}).Handler()), nil)
	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), obs, base)

	type call struct {
		method, path, body string
		status             int
	}

	changes := []call{
		{http.MethodPost, "/endpoints", `{"name":"New","protocol":"socks5","profile_id":"` + profile.ID + `","port":1081}`, http.StatusCreated},
		{http.MethodDelete, "/endpoints/" + gone.ID, "", http.StatusNoContent},
		{http.MethodPost, "/operations", `{"kind":"disconnect_profile","profile_id":"` + profile.ID + `"}`, http.StatusAccepted},
		{http.MethodPatch, "/profiles/" + profile.ID, `{"name":"Renamed"}`, http.StatusOK},
		{http.MethodPut, "/profiles/" + profile.ID + "/recovery", `{"enabled":true,"same_ip":false,"max_attempts":3}`, http.StatusOK},
	}

	var calls []call
	for round := range 3 {
		for _, path := range []string{"/shell-snapshot", "/endpoint-status", "/operations", "/routes", "/runtime-status",
			"/runtime-config", "/profiles?limit=200&offset=0", "/runtime-targets", "/events?after=0", "/metrics",
			"/metrics/history?range=live", "/dashboard", "/topology", "/ip-status", "/diagnostics", "/recovery-policies"} {
			calls = append(calls, call{http.MethodGet, path, "", http.StatusOK})
		}

		if round == 1 {
			for i, change := range changes {
				calls = slices.Insert(calls, len(calls)-3*i-1, change)
			}
		}
	}

	input, send := io.Pipe()
	answers, output := io.Pipe()
	served := make(chan error, 1)
	t.Cleanup(func() { send.Close() })

	go func() {
		served <- control.ServeDesktopIPC(input, output, h)
		output.Close()
	}()

	// Unanswered: the reader stops reading at its cap until a request ends. The pipe stays open until
	// every reply is in: a change still queued at EOF would not run.
	go func() {
		for i, c := range calls {
			body := cmp.Or(c.body, "null")
			line, _ := json.Marshal(control.DesktopRequest{Version: 2, ID: uint64(i + 1), Method: c.method, Path: c.path,
				Body: json.RawMessage(body)})

			if _, err := send.Write(append(line, '\n')); err != nil {
				return
			}
		}
	}()

	decoder := json.NewDecoder(answers)
	answered := map[uint64]bool{}

	for range calls {
		var reply control.DesktopResponse
		if err := decoder.Decode(&reply); err != nil {
			t.Fatal(err)
		}

		if reply.ID == 0 || reply.ID > uint64(len(calls)) || answered[reply.ID] {
			t.Fatalf("reply %d: %d %s", reply.ID, reply.Status, reply.Body)
		}

		answered[reply.ID] = true

		if c := calls[reply.ID-1]; reply.Status != c.status {
			t.Errorf("%s %s: %d %s", c.method, c.path, reply.Status, reply.Body)
		}
	}

	send.Close()

	if err := <-served; err != nil {
		t.Fatal(err)
	}

	var extra control.DesktopResponse
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("after the last reply: %+v %v", extra, err)
	}

	names := []string{}
	for _, endpoint := range store.Endpoints() {
		names = append(names, endpoint.Name)
	}

	if !slices.Equal(names, []string{"New"}) || store.Profiles()[0].Name != "Renamed" {
		t.Fatalf("endpoints %v, profiles %+v", names, store.Profiles())
	}
}

func TestReadRoutesShowOnlyMetadata(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	engine := &fakeEngine{snapshot: Snapshot{
		ObservedAt: &at,
		Routes: []ProfileRoute{{ProfileID: testProfile, RuntimeID: testRuntime, Namespace: testNamespace,
			LabState: control.LabTunnelConfigured, Generation: testGeneration, ReservationID: testHold, EgressIPv4: "192.0.2.10",
			LeasePrepared: true, MonitorHealthy: true, State: RouteReady, holdNamespace: testNamespace,
			DesiredTopology: control.TopologySingleHop, ObservedTopology: control.TopologySingleHop}},
		Reservations: []ReservedIP{{ID: testHold, ProfileID: testProfile, RuntimeID: testRuntime, Namespace: testNamespace,
			Generation: testGeneration, EgressIPv4: "192.0.2.10", ReservedAt: at}},
	}}

	reconciling, endReconcile := blocker()
	engine.reconcile = func() { <-reconciling }

	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), engine, gate, time.Now, nil)
	t.Cleanup(func() {
		endReconcile()
		m.Wait()
	})

	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), testEndpointAccess(t), testTargets(), nil, http.NotFoundHandler())

	want := map[string][]string{
		"tunnels": {"desired_topology", "generation", "lab_state", "namespace", "observed_topology", "profile_id", "runtime_id",
			"state", "verified_topology"},
		"reservations": {"egress_ipv4", "generation", "id", "namespace", "probed_at", "profile_id", "reserved_at", "runtime_id"},
		"leases":       {"monitor_healthy", "prepared", "profile_id", "reservation_id"},
	}

	if rec := serve(t, h, http.MethodGet, "/routes", ""); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"tunnels":[],"reservations":[],"leases":[]}` {
		t.Fatalf("before the reconcile: %d %s", rec.Code, rec.Body)
	}

	endReconcile()
	m.Wait()

	rec := serve(t, h, http.MethodGet, "/routes", "")

	var reply map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("routes: %d %v", rec.Code, err)
	}

	if got := slices.Sorted(maps.Keys(reply)); !slices.Equal(got, []string{"leases", "observed_at", "reservations", "tunnels"}) {
		t.Fatalf("routes: %v", got)
	}

	for section, keys := range want {
		var items []map[string]any
		if err := json.Unmarshal(reply[section], &items); err != nil || len(items) != 1 {
			t.Fatalf("%s: %s", section, reply[section])
		}

		if got := slices.Sorted(maps.Keys(items[0])); !slices.Equal(got, keys) {
			t.Fatalf("%s keys: %v", section, got)
		}
	}
}

func TestRequestsNeedTheJSONMediaType(t *testing.T) {
	for contentType, ok := range map[string]bool{
		"application/json":                true,
		"application/json; charset=utf-8": true,
		"application/jsonx":               false,
		"text/plain":                      false,
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/operations", strings.NewReader(`{"kind":"stop_profile","profile_id":"`+testProfile+`"}`))
		r.Header.Set("Content-Type", contentType)
		if _, err := decodeRequest(r); (err == nil) != ok {
			t.Errorf("operation, Content-Type %q: %v", contentType, err)
		}

		r = httptest.NewRequest(http.MethodPut, "/api/v1/recovery-policies/"+testProfile,
			strings.NewReader(`{"enabled":false,"same_ip":true,"max_attempts":3}`))
		r.Header.Set("Content-Type", contentType)
		if _, err := decodePolicy(r); (err == nil) != ok {
			t.Errorf("policy, Content-Type %q: %v", contentType, err)
		}
	}
}

func TestLargestImportFitsTheLimits(t *testing.T) {
	config := bytes.Repeat([]byte{'a'}, control.MaxWireGuardConfigBytes)

	body, err := json.Marshal(OperationRequest{Kind: OpImportConfig, ProfileID: testProfile,
		RuntimeID: "runtime_00000000000000000000000000000001", Config: config})
	if err != nil {
		t.Fatal(err)
	}

	envelope, err := json.Marshal(control.DesktopRequest{Version: 1, Method: http.MethodPost, Path: "/operations", Body: body})
	if err != nil || len(body) > maxOperationRequest || len(envelope) >= 32*1024 {
		t.Fatalf("request %d bytes, frame %d: %v", len(body), len(envelope), err)
	}

	r := httptest.NewRequest(http.MethodPost, "/api/v1/operations", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	request, err := decodeRequest(r)
	if err != nil || !bytes.Equal(request.Config, config) || request.validate() != nil {
		t.Fatalf("decode: %v", err)
	}

	tooLarge := httptest.NewRequest(http.MethodPost, "/api/v1/operations",
		bytes.NewReader(append(body[:len(body)-1], []byte(`,"stage_id":"`+strings.Repeat("x", 4096)+`"}`)...)))
	tooLarge.Header.Set("Content-Type", "application/json")

	if _, err := decodeRequest(tooLarge); err == nil {
		t.Fatal("a request over the limit decoded")
	}
}
