package desktop

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const testEndpoint = "proxy_0123456789abcdef"

type fakeListener struct {
	reservationID string
	ended         chan error
	linger        time.Duration
	stopErr       error
}

func (l *fakeListener) ReservationID() string { return l.reservationID }
func (l *fakeListener) Close() error          { return nil }

func (l *fakeListener) Serve(ctx context.Context, clientError func(error)) error {
	select {
	case <-ctx.Done():
		time.Sleep(l.linger)
		return l.stopErr
	case err := <-l.ended:
		return err
	}
}

type fakeKeys struct{ seed byte }

func (k fakeKeys) Initialize() error { return nil }

func (k fakeKeys) key() ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{k.seed}, ed25519.SeedSize))
}

func (k fakeKeys) PublicKey() (ed25519.PublicKey, error) {
	return k.key().Public().(ed25519.PublicKey), nil
}

func (k fakeKeys) Sign(message []byte) ([]byte, error) { return ed25519.Sign(k.key(), message), nil }

func testEndpointAccess(t *testing.T) endpointAccess {
	return endpointAccess{dataDir: t.TempDir(), registry: newEndpointRegistry(),
		openKeys: func(context.Context, string) (keystore.KeyStore, error) { return fakeKeys{seed: 7}, nil }, credentialsWait: time.Second}
}

// endpointFixture's listener is a stand-in: labops serves the real one.
type endpointFixture struct {
	*engineFixture
	endpointID string
	listener   *fakeListener
	listens    int
	listenErr  error
}

func newEndpointFixture(t *testing.T) *endpointFixture {
	f := &endpointFixture{engineFixture: newEngineFixture(t, testNamespace)}

	stored, err := storedEndpoints(f.dataDir)
	if err != nil || len(stored) != 1 {
		t.Fatal(stored, err)
	}

	f.endpointID = stored[0].ID
	f.listener = &fakeListener{reservationID: testHold, ended: make(chan error, 1)}
	f.engine.listen = func(ctx context.Context, endpointID string, step Step) (endpointListener, error) {
		f.listens++
		if f.listenErr != nil {
			return nil, f.listenErr
		}

		return f.listener, step("listen", false)
	}
	f.engine.stopWait = time.Second

	t.Cleanup(func() { _ = f.engine.endpoints.stopAll([]string{f.endpointID}, time.Second) })

	return f
}

func (f *endpointFixture) start() error {
	return f.engine.StartEndpoint(context.Background(), f.endpointID, f.step)
}

func (f *endpointFixture) stop() error {
	return f.engine.StopEndpoint(context.Background(), f.endpointID, f.step)
}

func (f *endpointFixture) state(t *testing.T, snapshot Snapshot) EndpointStatus {
	t.Helper()

	stored, err := storedEndpoints(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}

	view := f.engine.endpoints.view(stored, "", snapshot)
	if len(view.Items) != 1 {
		t.Fatalf("items %+v", view.Items)
	}

	return view.Items[0]
}

func readRoutes(profileID, state, reservationID string) Snapshot {
	at := time.Unix(100, 0).UTC()
	return Snapshot{ObservedAt: &at, Routes: []ProfileRoute{{ProfileID: profileID, State: state, ReservationID: reservationID}}}
}

func TestEndpointServesUntilStopped(t *testing.T) {
	f := newEndpointFixture(t)

	if got := f.state(t, readRoutes(f.profileID, RouteReady, testHold)); got.State != EndpointStopped || got.StartedAt != nil {
		t.Fatalf("before: %+v", got)
	}

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	if want := []string{"check_endpoint", "listen", "listening"}; !slices.Equal(f.steps, want) {
		t.Fatalf("steps %v", f.steps)
	}

	cases := []struct {
		name     string
		snapshot Snapshot
		want     string
	}{
		{"ready on its hold", readRoutes(f.profileID, RouteReady, testHold), EndpointReady},
		{"ready on another hold", readRoutes(f.profileID, RouteReady, "reservation_other"), EndpointDegraded},
		{"route needs attention", readRoutes(f.profileID, RouteAttention, testHold), EndpointDegraded},
		{"route gone", readRoutes("profile_ffffffffffffffff", RouteReady, testHold), EndpointDegraded},
		{"route unread", readRoutes(f.profileID, RouteUnknown, testHold), EndpointListening},
		{"no reconcile yet", Snapshot{}, EndpointListening},
		{"journal unread", func() Snapshot {
			s := readRoutes(f.profileID, RouteReady, testHold)
			s.JournalErrorCode = "RESERVATION_BUSY"
			return s
		}(), EndpointListening},
	}

	for _, c := range cases {
		got := f.state(t, c.snapshot)
		if got.State != c.want || got.ReservationID != testHold || got.StartedAt == nil {
			t.Errorf("%s: %+v", c.name, got)
		}
	}

	f.steps = nil
	if err := f.stop(); err != nil {
		t.Fatal(err)
	}

	if want := []string{"stop_listener!", "stopped"}; !slices.Equal(f.steps, want) {
		t.Fatalf("stop steps %v", f.steps)
	}

	if got := f.state(t, readRoutes(f.profileID, RouteReady, testHold)); got.State != EndpointStopped {
		t.Fatalf("after: %+v", got)
	}

	if err := f.stop(); err != nil {
		t.Fatalf("stopping a stopped endpoint: %v", err)
	}
}

func TestEndpointStartRefusals(t *testing.T) {
	f := newEndpointFixture(t)

	if err := f.engine.StartEndpoint(context.Background(), "proxy_ffffffffffffffff", f.step); code(err) != CodeEndpointNotFound {
		t.Fatalf("unknown endpoint: %v", err)
	}

	f.listenErr = labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "x")
	if err := f.start(); code(err) != labruntime.CodeRuntimeUntrusted {
		t.Fatalf("listen failure: %v", err)
	}

	if f.engine.endpoints.active(f.endpointID) {
		t.Fatal("a failed start stays claimed")
	}

	f.listenErr = nil
	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	if err := f.start(); code(err) != CodeEndpointActive || f.listens != 2 {
		t.Fatalf("second start: %v after %d listens", err, f.listens)
	}
}

func TestEndpointFaultIsShownUntilTheNextStart(t *testing.T) {
	f := newEndpointFixture(t)

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	f.listener.ended <- errors.New("accept failed")
	waitFor(t, "the listener to end", func() bool { return !f.engine.endpoints.active(f.endpointID) })

	if got := f.state(t, readRoutes(f.profileID, RouteReady, testHold)); got.State != EndpointFaulted ||
		got.ErrorCode != CodeEndpointFailed {
		t.Fatalf("faulted: %+v", got)
	}

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	if got := f.state(t, readRoutes(f.profileID, RouteReady, testHold)); got.State != EndpointReady || got.ErrorCode != "" {
		t.Fatalf("restarted: %+v", got)
	}

	f.listener.stopErr = errors.New("closed by stop")
	if err := f.stop(); err != nil {
		t.Fatal(err)
	}

	if got := f.state(t, readRoutes(f.profileID, RouteReady, testHold)); got.State != EndpointStopped || got.ErrorCode != "" {
		t.Fatalf("stopped: %+v", got)
	}
}

func TestEndpointStopThatOutlastsItsWaitIsUncertain(t *testing.T) {
	f := newEndpointFixture(t)
	f.listener.linger = 200 * time.Millisecond
	f.engine.stopWait = 10 * time.Millisecond

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	err := f.stop()
	if status, c := classify(err, true); status != OpUncertain || c != labruntime.CodeStateUncertain {
		t.Fatalf("stop: %v (%s %s)", err, status, c)
	}

	waitFor(t, "the listener to end", func() bool { return !f.engine.endpoints.active(f.endpointID) })
}

func TestEndpointShutdownWaitsForStartingListener(t *testing.T) {
	registry := newEndpointRegistry()
	if err := registry.claim(control.ProxyEndpoint{ID: testEndpoint}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := registry.shutdown(ctx); code(err) != labruntime.CodeStateUncertain {
		t.Fatalf("shutdown with a starting listener: %v", err)
	}

	registry.serve(testEndpoint, &fakeListener{}, time.Now())
	wait, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := registry.shutdown(wait); err != nil || registry.active(testEndpoint) {
		t.Fatalf("the late listener did not stop: %v", err)
	}
}

// Even one admitted before the endpoint started is refused under the gate.
func TestServedEndpointBlocksConnectAndImport(t *testing.T) {
	f := newEndpointFixture(t)

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	f.steps = nil

	if _, err := f.connect(testStage); code(err) != CodeEndpointActive || !slices.Equal(f.steps, []string{"validate"}) {
		t.Fatalf("connect: %v %v", err, f.steps)
	}

	f.steps = nil

	if _, err := f.importConfig([]byte("[Interface]\n")); code(err) != CodeEndpointActive ||
		!slices.Equal(f.steps, []string{"validate"}) {
		t.Fatalf("import: %v %v", err, f.steps)
	}
}

func TestServedEndpointBlocksDisconnectAndUnbind(t *testing.T) {
	f := newEndpointFixture(t)

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	for _, kind := range []OperationKind{OpDisconnect, OpUnbind} {
		if _, err := f.engine.Admit(OperationRequest{Kind: kind, ProfileID: f.profileID}); code(err) != CodeEndpointActive {
			t.Errorf("admit %s: %v", kind, err)
		}
	}

	if err := f.disconnect(); code(err) != CodeEndpointActive || slices.Contains(f.ops.calls, "ReleaseEgress") {
		t.Fatalf("disconnect: %v %v", err, f.ops.calls)
	}

	if err := f.engine.Unbind(context.Background(), f.profileID, f.step); code(err) != CodeEndpointActive ||
		slices.Contains(f.ops.calls, "UnbindProfile") {
		t.Fatalf("unbind: %v %v", err, f.ops.calls)
	}

	if err := f.stop(); err != nil {
		t.Fatal(err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpDisconnect, ProfileID: f.profileID}); err != nil {
		t.Fatalf("admit after stop: %v", err)
	}
}

func TestAdmitEndpointOperations(t *testing.T) {
	f := newEndpointFixture(t)

	if runtime, err := f.engine.Admit(OperationRequest{Kind: OpStartProxy, EndpointID: f.endpointID}); err != nil ||
		runtime != testRuntime {
		t.Fatalf("start: %q %v", runtime, err)
	}

	for _, kind := range []OperationKind{OpStartProxy, OpStopProxy} {
		if _, err := f.engine.Admit(OperationRequest{Kind: kind, EndpointID: "proxy_ffffffffffffffff"}); code(err) != CodeEndpointNotFound {
			t.Errorf("%s unknown: %v", kind, err)
		}
	}

	if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
		s.RemoveBinding(f.profileID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpStartProxy, EndpointID: f.endpointID}); code(err) != CodeProfileNotBound {
		t.Fatalf("unbound: %v", err)
	}
}

var claimedEndpoint = control.ProxyEndpoint{ID: testEndpoint, Name: "Gone", ProfileID: testProfile, Protocol: "socks5", Port: 18080}

func TestDeletedWhileServedStaysListed(t *testing.T) {
	r := newEndpointRegistry()
	if err := r.claim(claimedEndpoint); err != nil {
		t.Fatal(err)
	}

	routes := readRoutes(testProfile, RouteReady, testHold)
	shown := func(item EndpointStatus) bool {
		return item.EndpointID == testEndpoint && item.Name == "Gone" && item.Port == 18080 && item.Protocol == "socks5"
	}

	if view := r.view(nil, "", routes); len(view.Items) != 1 || !shown(view.Items[0]) ||
		view.Items[0].State != EndpointStarting || view.Items[0].ErrorCode != CodeEndpointNotFound {
		t.Fatalf("deleted while starting: %+v", view.Items)
	}

	listener := &fakeListener{reservationID: testHold, ended: make(chan error, 1)}
	r.serve(testEndpoint, listener, time.Unix(5, 0))
	t.Cleanup(func() { _ = r.stopAll([]string{testEndpoint}, time.Second) })

	view := r.view(nil, "", routes)
	if len(view.Items) != 1 || !shown(view.Items[0]) || view.Items[0].State != EndpointDegraded ||
		view.Items[0].ErrorCode != CodeEndpointNotFound || view.Items[0].StartedAt == nil {
		t.Fatalf("deleted while served: %+v", view.Items)
	}

	view = r.view(nil, CodeStateUnavailable, routes)
	if view.ErrorCode != CodeStateUnavailable || view.ObservedAt == nil || len(view.Items) != 1 || !shown(view.Items[0]) ||
		view.Items[0].State != EndpointReady || view.Items[0].ErrorCode != "" {
		t.Fatalf("store unread: %+v %+v", view, view.Items)
	}
}

func TestDeleteKeepsStartsOut(t *testing.T) {
	r := newEndpointRegistry()
	claimed := make(chan error, 1)

	if !r.whileIdle(testEndpoint, func() {
		go func() { claimed <- r.claim(claimedEndpoint) }()

		select {
		case err := <-claimed:
			if code(err) != CodeEndpointActive {
				t.Errorf("a start during deletion: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("a start waited for deletion I/O")
		}
	}) {
		t.Fatal("an idle endpoint refused")
	}

	if err := r.claim(claimedEndpoint); err != nil {
		t.Fatal(err)
	}

	ran := false
	if r.whileIdle(testEndpoint, func() { ran = true }) || ran {
		t.Fatal("a claimed endpoint was deleted")
	}
}

func TestEndpointRoutes(t *testing.T) {
	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	access := testEndpointAccess(t)

	store, err := control.NewStore(access.dataDir + "/state.json")
	if err != nil {
		t.Fatal(err)
	}

	profile, err := store.CreateProfile("Test")
	if err != nil {
		t.Fatal(err)
	}

	endpoint, err := store.CreateEndpoint("Local", "socks5", profile.ID, 1080)
	if err != nil {
		t.Fatal(err)
	}

	deleted := 0
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deleted++
		w.WriteHeader(http.StatusNoContent)
	})

	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), nil, base)

	rec := serve(t, h, http.MethodGet, "/endpoint-status", "")

	var view struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != http.StatusOK || len(view.Items) != 1 {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}

	if got := slices.Sorted(maps.Keys(view.Items[0])); !slices.Equal(got,
		[]string{"endpoint_id", "listen_host", "name", "port", "profile_id", "protocol", "state"}) {
		t.Fatalf("status keys: %v", got)
	}

	rec = serve(t, h, http.MethodGet, "/endpoints/"+endpoint.ID+"/credentials", "")

	var credentials control.EndpointCredentials
	if err := json.Unmarshal(rec.Body.Bytes(), &credentials); err != nil || rec.Code != http.StatusOK ||
		credentials.Username == "" || credentials.Password == "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("credentials: %d %s", rec.Code, rec.Body)
	}

	if strings.Contains(serve(t, h, http.MethodGet, "/endpoint-status", "").Body.String(), credentials.Password) {
		t.Fatal("the status names the password")
	}

	if rec := serve(t, h, http.MethodGet, "/endpoints/proxy_ffffffffffffffff/credentials", ""); rec.Code != http.StatusNotFound ||
		errorCode(t, rec) != CodeEndpointNotFound {
		t.Fatalf("unknown credentials: %d %s", rec.Code, rec.Body)
	}

	if err := access.registry.claim(endpoint); err != nil {
		t.Fatal(err)
	}

	if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != http.StatusConflict ||
		errorCode(t, rec) != CodeEndpointActive || deleted != 0 {
		t.Fatalf("delete while starting: %d %s", rec.Code, rec.Body)
	}

	access.registry.serve(endpoint.ID, &fakeListener{reservationID: testHold, ended: make(chan error, 1)}, time.Unix(5, 0))

	rec = serve(t, h, http.MethodGet, "/endpoint-status", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || len(view.Items) != 1 {
		t.Fatalf("served status: %d %s", rec.Code, rec.Body)
	}

	if got := slices.Sorted(maps.Keys(view.Items[0])); !slices.Equal(got,
		[]string{"endpoint_id", "listen_host", "listener_id", "name", "port", "profile_id", "protocol", "reservation_id",
			"started_at", "state"}) ||
		strings.Contains(rec.Body.String(), credentials.Password) || strings.Contains(rec.Body.String(), credentials.Username) {
		t.Fatalf("served status keys: %v", got)
	}

	statePath := filepath.Join(access.dataDir, "state.json")

	saved, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(statePath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	var unread EndpointView
	rec = serve(t, h, http.MethodGet, "/endpoint-status", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &unread); err != nil || rec.Code != http.StatusOK ||
		unread.ErrorCode != CodeStateUnavailable || len(unread.Items) != 1 || unread.Items[0].EndpointID != endpoint.ID ||
		unread.Items[0].Name != "Local" {
		t.Fatalf("unreadable store: %d %s", rec.Code, rec.Body)
	}

	if err := access.registry.stopAll([]string{endpoint.ID}, time.Second); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(statePath, saved, 0o600); err != nil {
		t.Fatal(err)
	}

	if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != http.StatusNoContent || deleted != 1 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
}

// A delete is recorded only once the store has it, with the profile the endpoint belonged to.
func TestEndpointDeleteIsRecorded(t *testing.T) {
	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	access := testEndpointAccess(t)
	access.registry.events = newEventLog(time.Now)

	store, err := control.NewStore(filepath.Join(access.dataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	access.profiles = store

	profile, err := store.CreateProfile("Test")
	if err != nil {
		t.Fatal(err)
	}

	endpoint, err := store.CreateEndpoint("Local", "socks5", profile.ID, 1080)
	if err != nil {
		t.Fatal(err)
	}

	// failWith stands for the store's own refusals: the serving lock held elsewhere (409), a failed save (500),
	// with failCode as its reply's code when set.
	failWith, failCode := 0, ""
	api := (&control.API{Store: store}).Handler()
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failWith != 0 {
			w.WriteHeader(failWith)
			if failCode != "" {
				_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":"m"}}`, failCode)
			}

			return
		}

		api.ServeHTTP(w, r)
	})

	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), nil, base)

	deletes := func() []Event {
		var out []Event
		for _, e := range access.registry.events.since(0).Items {
			if e.Code == EventEndpointDeleted {
				out = append(out, e)
			}
		}

		return out
	}

	if err := access.registry.claim(endpoint); err != nil {
		t.Fatal(err)
	}

	if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != http.StatusConflict ||
		errorCode(t, rec) != CodeEndpointActive || len(deletes()) != 0 {
		t.Fatalf("delete while starting: %d %s %v", rec.Code, rec.Body, deletes())
	}

	access.registry.unclaim(endpoint.ID)

	if rec := serve(t, h, http.MethodDelete, "/endpoints/proxy_ffffffffffffffff", ""); rec.Code != http.StatusNotFound ||
		len(deletes()) != 0 {
		t.Fatalf("unknown endpoint: %d %s %v", rec.Code, rec.Body, deletes())
	}

	for _, status := range []int{http.StatusConflict, http.StatusInternalServerError} {
		failWith = status
		if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != status || len(deletes()) != 0 {
			t.Fatalf("store refusal %d: %d %v", status, rec.Code, deletes())
		}
	}

	failCode = control.CodeInternalError
	if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != 500 || len(deletes()) != 0 {
		t.Fatalf("generic failure: %d %v", rec.Code, deletes())
	}

	failCode = control.CodeStateUnsynced
	if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != 500 || len(deletes()) != 1 ||
		deletes()[0].Level != LevelWarning || deletes()[0].ErrorCode != control.CodeStateUnsynced {
		t.Fatalf("unsynced: %d %+v", rec.Code, deletes())
	}

	failWith, failCode = 0, ""

	if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}

	if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete: %d %s", rec.Code, rec.Body)
	}

	// Gone from the store, as by an external edit: a generic failure still emits nothing.
	failWith, failCode = http.StatusInternalServerError, control.CodeInternalError
	if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != 500 || len(deletes()) != 2 {
		t.Fatalf("generic failure, endpoint gone: %d %v", rec.Code, deletes())
	}

	failWith, failCode = 0, ""

	got := deletes()
	if len(got) != 2 || got[1].EndpointID != endpoint.ID || got[1].ProfileID != profile.ID || got[1].Level != LevelInfo ||
		got[1].ErrorCode != "" {
		t.Fatalf("events: %+v", got)
	}

	// The status kept is the one the client got: a body with no header is 200, a second header is ignored.
	for want, write := range map[int]func(http.ResponseWriter){
		http.StatusOK:        func(w http.ResponseWriter) { _, _ = w.Write([]byte("{}")) },
		http.StatusNoContent: func(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent); w.WriteHeader(http.StatusConflict) },
	} {
		rec := httptest.NewRecorder()
		reply := &statusWriter{ResponseWriter: rec}
		write(reply)

		if reply.status != want || rec.Code != want {
			t.Fatalf("kept %d, sent %d, want %d", reply.status, rec.Code, want)
		}
	}
}

// An endpoint reassigned by hand is reported with the profile the file names, as the delete reads it.
func TestEndpointDeleteReportsTheProfileInTheFile(t *testing.T) {
	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	access := testEndpointAccess(t)
	access.registry.events = newEventLog(time.Now)
	path := filepath.Join(access.dataDir, "state.json")

	store, err := control.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	access.profiles = store

	var ids []string
	for _, name := range []string{"First", "Second"} {
		profile, err := store.CreateProfile(name)
		if err != nil {
			t.Fatal(err)
		}

		ids = append(ids, profile.ID)
	}

	endpoint, err := store.CreateEndpoint("Local", "socks5", ids[0], 1080)
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	moved := strings.Replace(string(data), `"profile_id": "`+ids[0]+`"`, `"profile_id": "`+ids[1]+`"`, 1)
	if err := os.WriteFile(path, []byte(moved), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), nil,
		(&control.API{Store: store}).Handler())

	if rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}

	events := access.registry.events.since(0).Items
	if !slices.ContainsFunc(events, func(e Event) bool { return e.Code == EventEndpointDeleted && e.ProfileID == ids[1] }) {
		t.Fatalf("events: %+v", events)
	}
}

func TestEndpointDeleteRefusesAnUnreadableFile(t *testing.T) {
	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	access := testEndpointAccess(t)
	access.registry.events = newEventLog(time.Now)
	path := filepath.Join(access.dataDir, "state.json")

	store, err := control.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	access.profiles = store

	profile, err := store.CreateProfile("First")
	if err != nil {
		t.Fatal(err)
	}

	endpoint, err := store.CreateEndpoint("Local", "socks5", profile.ID, 1080)
	if err != nil {
		t.Fatal(err)
	}

	const corrupt = `{"version": 9}`
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), nil,
		(&control.API{Store: store}).Handler())

	rec := serve(t, h, http.MethodDelete, "/endpoints/"+endpoint.ID, "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), CodeStateStore) {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}

	if data, err := os.ReadFile(path); err != nil || string(data) != corrupt {
		t.Fatalf("the file changed: %q %v", data, err)
	}

	if events := access.registry.events.since(0).Items; slices.ContainsFunc(events,
		func(e Event) bool { return e.Code == EventEndpointDeleted }) {
		t.Fatalf("events: %+v", events)
	}
}

func TestCredentialsReadIsBounded(t *testing.T) {
	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)

	access := testEndpointAccess(t)
	access.credentialsWait = 50 * time.Millisecond
	access.openKeys = func(ctx context.Context, _ string) (keystore.KeyStore, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), nil, http.NotFoundHandler())

	started := time.Now()
	rec := serve(t, h, http.MethodGet, "/endpoints/"+testEndpoint+"/credentials", "")

	if rec.Code != http.StatusServiceUnavailable || errorCode(t, rec) != CodeKeysUnavailable || time.Since(started) > 5*time.Second {
		t.Fatalf("blocked key: %d %s after %v", rec.Code, rec.Body, time.Since(started))
	}
}
