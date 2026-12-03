package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	release := make(chan struct{})
	engine := &fakeEngine{connect: func(ctx context.Context, step Step) (string, error) {
		<-release
		return "", nil
	}}

	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), engine, gate, time.Now, nil)
	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), http.NotFoundHandler())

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
	for _, path := range []string{"/operations", "/operations/" + op.ID, "/snapshot", "/runtime-status"} {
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

	close(release)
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

	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), http.NotFoundHandler())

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
