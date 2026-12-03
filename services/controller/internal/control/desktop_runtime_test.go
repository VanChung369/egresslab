package control

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func desktopRuntimeCall(t *testing.T, handler http.Handler, paths ...string) []DesktopResponse {
	t.Helper()

	var input strings.Builder
	for _, path := range paths {
		line, _ := json.Marshal(DesktopRequest{Version: 1, Method: "GET", Path: path, Body: json.RawMessage("null")})
		input.Write(append(line, '\n'))
	}

	var output bytes.Buffer
	if err := ServeDesktopIPC(strings.NewReader(input.String()), &output, handler); err != nil {
		t.Fatal(err)
	}

	return desktopReplies(t, output.Bytes(), len(paths))
}

func TestDesktopRuntimeConfig(t *testing.T) {
	dir := t.TempDir()
	handler := DesktopRuntimeHandler(dir, desktopTestAPI(t).Handler())

	replies := desktopRuntimeCall(t, handler, "/runtime-config", "/health")

	if replies[0].Status != 200 || string(bytes.TrimSpace(replies[0].Body)) != `{"runtimes":[],"bindings":[]}` {
		t.Fatalf("empty: %d %s", replies[0].Status, replies[0].Body)
	}

	if replies[1].Status != 200 {
		t.Fatalf("health through the wrapper: %d %s", replies[1].Status, replies[1].Body)
	}

	// In UTC: a time read back from JSON keeps time.Local only where the machine's offset matches,
	// so == would pass at +07 and fail on CI.
	runtime := trusted(testRuntimeA, "lima", "egresslab")
	runtime.TrustedAt = runtime.TrustedAt.UTC()
	binding := RuntimeBinding{ProfileID: "profile_0123456789abcdef", RuntimeID: testRuntimeA,
		Namespace: "egresslab-lab-0123456789abcdef", HelperEpoch: "helper_0123456789abcdef0123456789abcdef", UpdatedAt: time.Unix(2, 0).UTC()}

	if _, err := UpdateRuntimeState(dir, func(s *RuntimeState) error {
		if err := s.Trust(runtime); err != nil {
			return err
		}

		return s.SetBinding(binding)
	}); err != nil {
		t.Fatal(err)
	}

	var config DesktopRuntimeConfig

	reply := desktopRuntimeCall(t, handler, "/runtime-config")[0]
	if reply.Status != 200 || json.Unmarshal(reply.Body, &config) != nil {
		t.Fatalf("saved: %d %s", reply.Status, reply.Body)
	}

	if len(config.Runtimes) != 1 || config.Runtimes[0] != runtime ||
		len(config.Bindings) != 1 || config.Bindings[0] != binding {
		t.Fatalf("saved: %+v", config)
	}
}

func TestDesktopRuntimeConfigUnreadable(t *testing.T) {
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, RuntimeStateFile), []byte(`{"version":1,"runtimes":[],"extra":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	reply := desktopRuntimeCall(t, DesktopRuntimeHandler(dir, desktopTestAPI(t).Handler()), "/runtime-config")[0]

	var body struct {
		Error apiError `json:"error"`
	}

	if reply.Status != 503 || json.Unmarshal(reply.Body, &body) != nil || body.Error.Code != "RUNTIME_STATE_UNAVAILABLE" {
		t.Fatalf("unreadable: %d %s", reply.Status, reply.Body)
	}

	if strings.Contains(string(reply.Body), dir) || strings.Contains(string(reply.Body), RuntimeStateFile) {
		t.Fatalf("the reply names the file: %s", reply.Body)
	}
}

func TestHTTPAPIHasNoRuntimeConfig(t *testing.T) {
	recorder := httptest.NewRecorder()
	desktopTestAPI(t).Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "http://127.0.0.1/api/v1/runtime-config", nil))

	if recorder.Code != 404 {
		t.Fatalf("HTTP API answered %d %s", recorder.Code, recorder.Body)
	}
}
