package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCreateAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")

	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	p, err := store.CreateProfile("Japan Lab")
	if err != nil {
		t.Fatal(err)
	}

	if !p.UniqueIPRequired || !p.KillSwitchRequired || p.Status != "unconfigured" {
		t.Fatal("profile must be fail-closed", p)
	}

	e, err := store.CreateEndpoint("QA Proxy", "socks5", p.ID, 1080)
	if err != nil {
		t.Fatal(err)
	}

	if e.Status != "draft" || e.ListenHost != "127.0.0.1" {
		t.Fatal("unverified endpoint must remain inactive and bound to localhost", e)
	}

	if _, err = store.CreateEndpoint("Second", "socks5", p.ID, 1080); err == nil {
		t.Fatal("duplicate port allowed")
	}

	if err = store.DeleteProfile(p.ID); err == nil {
		t.Fatal("in-use profile deleted")
	}

	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	if len(reloaded.Profiles()) != 1 || len(reloaded.Endpoints()) != 1 {
		t.Fatal("persistence failed")
	}

	if err = reloaded.DeleteEndpoint(e.ID); err != nil {
		t.Fatal(err)
	}

	if err = reloaded.DeleteProfile(p.ID); err != nil {
		t.Fatal(err)
	}
}

func TestLoopbackHTTPControlRequiresBearer(t *testing.T) {
	api := desktopTestAPI(t)
	h := api.HTTPHandler("test-token")
	for _, tc := range []struct {
		method, authorization string
		status                int
	}{
		{http.MethodGet, "", http.StatusUnauthorized},
		{http.MethodGet, "Bearer wrong", http.StatusUnauthorized},
		{http.MethodGet, "Bearer test-token", http.StatusOK},
		{http.MethodOptions, "", http.StatusNoContent},
	} {
		r := httptest.NewRequest(tc.method, "http://127.0.0.1/api/v1/profiles", nil)
		r.Header.Set("Origin", "http://127.0.0.1:5173")
		r.Header.Set("Authorization", tc.authorization)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status || w.Header().Get("Access-Control-Allow-Origin") == "" {
			t.Fatalf("%s got %d, want %d", tc.method, w.Code, tc.status)
		}
	}
}

func TestControlTokenMeetsTheAgentTokenRule(t *testing.T) {
	valid := strings.Repeat("0123456789abcdef", 4)
	for token, ok := range map[string]bool{
		"":                     false,
		"test-token":           false,
		valid[:62]:             false,
		valid + "00":           false,
		valid[:63] + "g":       false,
		valid:                  true,
		strings.ToUpper(valid): true,
	} {
		if err := CheckControlToken(token); (err == nil) != ok {
			t.Errorf("token %q: %v", token, err)
		}
	}
}

func TestJSONContentTypeIsAMediaType(t *testing.T) {
	for contentType, ok := range map[string]bool{
		"application/json":                true,
		"application/json; charset=utf-8": true,
		"Application/JSON":                true,
		"application/jsonx":               false,
		"application/json-seq":            false,
		"application/json; charset":       false,
		"text/plain":                      false,
		"":                                false,
	} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/profiles", strings.NewReader(`{"name":"Media"}`))
		r.Header.Set("Content-Type", contentType)
		var input struct {
			Name string `json:"name"`
		}
		if err := requestJSON(r, &input); (err == nil) != ok {
			t.Errorf("Content-Type %q: %v", contentType, err)
		}
	}
}

func TestDevelopmentOriginOnlyInDevelopmentBuilds(t *testing.T) {
	saved := Version
	t.Cleanup(func() { Version = saved })

	for _, tc := range []struct {
		version, origin string
		status          int
	}{
		{DevelopmentVersion, "http://127.0.0.1:5173", http.StatusNoContent},
		{DevelopmentVersion, "http://localhost:5173", http.StatusNoContent},
		{"0.3.0", "http://127.0.0.1:5173", http.StatusForbidden},
		{"0.3.0", "http://localhost:5173", http.StatusForbidden},
		{"0.3.0", "tauri://localhost", http.StatusNoContent},
	} {
		Version = tc.version
		r := httptest.NewRequest(http.MethodOptions, "http://127.0.0.1/api/v1/profiles", nil)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		desktopTestAPI(t).HTTPHandler("test-token").ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("version %s, origin %s: %d, want %d", tc.version, tc.origin, w.Code, tc.status)
		}
	}
}

func TestAPI(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer((&API{Store: store, Started: time.Now()}).Handler())
	defer ts.Close()

	resp, err := ts.Client().Get(ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health: %d", resp.StatusCode)
	}

	resp.Body.Close()

	payload, _ := json.Marshal(map[string]string{"name": "Research Route"})

	resp, err = ts.Client().Post(ts.URL+"/api/v1/profiles", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != 201 {
		t.Fatalf("create profile: %d", resp.StatusCode)
	}

	var profile RoutingProfile
	if err := json.NewDecoder(resp.Body).Decode(&profile); err != nil {
		t.Fatal(err)
	}

	resp.Body.Close()

	endpointRequest, _ := json.Marshal(map[string]any{
		"name":       "Safe Proxy",
		"protocol":   "socks5",
		"port":       1080,
		"profile_id": profile.ID,
	})

	resp, err = ts.Client().Post(ts.URL+"/api/v1/endpoints", "application/json", bytes.NewReader(endpointRequest))
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != 201 {
		t.Fatalf("create endpoint: %d", resp.StatusCode)
	}

	var endpoint ProxyEndpoint
	if err := json.NewDecoder(resp.Body).Decode(&endpoint); err != nil {
		t.Fatal(err)
	}

	resp.Body.Close()

	resp, err = ts.Client().Post(
		ts.URL+"/api/v1/endpoints/"+endpoint.ID+"/start",
		"application/json",
		bytes.NewReader([]byte("{}")),
	)
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("unverified route activated: %d", resp.StatusCode)
	}

	resp.Body.Close()

	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/profiles", bytes.NewReader(payload))
	req.Header.Set("Origin", "https://untrusted.test")
	req.Header.Set("Content-Type", "application/json")

	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("untrusted browser origin accepted: %d", resp.StatusCode)
	}

	resp.Body.Close()
}

// DNS rebinding: an attacker page resolves its own domain to 127.0.0.1, so its
// same-origin GETs arrive with no Origin header but with the attacker's Host.
func TestRejectsNonLoopbackHost(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer((&API{Store: store, Started: time.Now()}).Handler())
	defer ts.Close()

	hosts := []string{
		"attacker.example:8787",
		"attacker.example",
		"127.0.0.1.attacker.example:8787",
	}

	for _, host := range hosts {
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/profiles", nil)
		req.Host = host

		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}

		resp.Body.Close()

		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("host %q accepted: %d", host, resp.StatusCode)
		}
	}
}

func TestIsLoopbackHost(t *testing.T) {
	allowed := []string{
		"127.0.0.1:8787",
		"localhost:8787",
		"LocalHost",
		"[::1]:8787",
	}

	for _, host := range allowed {
		if !isLoopbackHost(host) {
			t.Errorf("loopback host %q rejected", host)
		}
	}

	blocked := []string{
		"",
		"attacker.example",
		"localhost.attacker.example:8787",
		"192.168.1.10:8787",
		"[::2]:8787",
	}

	for _, host := range blocked {
		if isLoopbackHost(host) {
			t.Errorf("non-loopback host %q accepted", host)
		}
	}
}

func TestAPIDeleteProfileNeedsItsGuard(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	profile, err := store.CreateProfile("Guarded")
	if err != nil {
		t.Fatal(err)
	}

	remove := func(path string, api *API) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		api.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "http://127.0.0.1/api/v1/profiles/"+path, nil))
		return rec
	}

	if rec := remove(profile.ID, &API{Store: store}); rec.Code != http.StatusConflict ||
		!bytes.Contains(rec.Body.Bytes(), []byte("PROFILE_DELETE_UNAVAILABLE")) || len(store.Profiles()) != 1 {
		t.Fatalf("without a guard: %d %s", rec.Code, rec.Body)
	}

	refused := &API{Store: store, ProfileDelete: func(context.Context, string) error {
		return &ProfileRefusal{Code: "PROFILE_BOUND", Message: "bound"}
	}}

	if rec := remove(profile.ID, refused); rec.Code != http.StatusConflict || !bytes.Contains(rec.Body.Bytes(), []byte("PROFILE_BOUND")) {
		t.Fatalf("refused: %d %s", rec.Code, rec.Body)
	}

	guarded := &API{Store: store, ProfileDelete: func(_ context.Context, id string) error { return store.DeleteProfile(id) }}

	if rec := remove(profile.ID, guarded); rec.Code != http.StatusNoContent || len(store.Profiles()) != 0 {
		t.Fatalf("guarded: %d %s", rec.Code, rec.Body)
	}

	if rec := remove(profile.ID, guarded); rec.Code != http.StatusNotFound {
		t.Fatalf("again: %d %s", rec.Code, rec.Body)
	}
}
