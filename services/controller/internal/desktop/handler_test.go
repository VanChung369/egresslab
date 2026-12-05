package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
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
		`{"version":1,"method":"POST","path":"/operations","body":{"kind":"disconnect_profile","profile_id":"` + testProfile + `"}}`,
		`{"version":1,"method":"GET","path":"/operations","body":null}`,
		`{"version":1,"method":"GET","path":"/runtime-status","body":null}`,
		`{"version":1,"method":"GET","path":"/operations/op_x","body":null}`,
		`{"version":1,"method":"DELETE","path":"/operations/op_00000000000000000000000000000000","body":null}`,
		`{"version":1,"method":"PUT","path":"/operations","body":null}`,
	}

	var out bytes.Buffer
	if err := control.ServeDesktopIPC(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, h); err != nil {
		t.Fatal(err)
	}

	want := []int{http.StatusAccepted, http.StatusOK, http.StatusOK, http.StatusForbidden, http.StatusForbidden, http.StatusForbidden}

	decoder := json.NewDecoder(&out)
	for i, status := range want {
		var reply control.DesktopResponse
		if err := decoder.Decode(&reply); err != nil {
			t.Fatal(err)
		}

		if reply.Status != status {
			t.Errorf("%s: %d", lines[i], reply.Status)
		}
	}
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

	base := control.DesktopProfileHandler(store, control.DesktopRuntimeHandler(access.dataDir, (&control.API{Store: store}).Handler()))
	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), nil, base)

	request := func(method, path string) string {
		return `{"version":1,"method":"` + method + `","path":"` + path + `","body":null}`
	}

	lines := []string{request(http.MethodGet, "/shell-snapshot")}
	for _, part := range shellParts {
		lines = append(lines, request(http.MethodGet, part.path))
	}

	lines = append(lines, request(http.MethodPost, "/shell-snapshot"), request(http.MethodGet, "/shell-snapshot?limit=1&offset=0"))

	var out bytes.Buffer
	if err := control.ServeDesktopIPC(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, h); err != nil {
		t.Fatal(err)
	}

	replies := make([]control.DesktopResponse, len(lines))
	decoder := json.NewDecoder(&out)

	for i := range replies {
		if err := decoder.Decode(&replies[i]); err != nil {
			t.Fatal(err)
		}
	}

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

func TestReadRoutesShowOnlyMetadata(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	engine := &fakeEngine{snapshot: Snapshot{
		ObservedAt: &at,
		Routes: []ProfileRoute{{ProfileID: testProfile, RuntimeID: testRuntime, Namespace: testNamespace,
			LabState: control.LabTunnelConfigured, Generation: testGeneration, ReservationID: testHold, EgressIPv4: "192.0.2.10",
			LeasePrepared: true, MonitorHealthy: true, State: RouteReady, holdNamespace: testNamespace}},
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
		"tunnels":      {"generation", "lab_state", "namespace", "profile_id", "runtime_id", "state"},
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
