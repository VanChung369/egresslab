package control

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func desktopTestAPI(t *testing.T) *API {
	t.Helper()

	store, err := NewStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	return &API{Store: store, Started: time.Now()}
}

func TestDesktopEndpointPortEdit(t *testing.T) {
	api := desktopTestAPI(t)
	profile, err := api.Store.CreateProfile("Lab")
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := api.Store.CreateEndpoint("Edited", ProxyProtocolSOCKS5, profile.ID, 1080)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Store.CreateEndpoint("Other", ProxyProtocolHTTPConnect, profile.ID, 1081); err != nil {
		t.Fatal(err)
	}
	handler := DesktopEndpointHandler(api.Store, api.Handler(), nil)
	path := `{"method":"PATCH","path":"/endpoints/` + endpoint.ID + `","body":`
	replies := desktopExchange(t, handler,
		path+`{"port":1081}}`,
		path+`{"port":1082}}`)
	if replies[0].Status != http.StatusConflict || replies[1].Status != http.StatusOK {
		t.Fatalf("port edits: %+v", replies)
	}
	reloaded, err := NewStore(api.Store.path)
	if err != nil {
		t.Fatal(err)
	}
	endpoint.Port = 1082
	if got := reloaded.Endpoints()[0]; got != endpoint {
		t.Fatalf("edited endpoint = %+v, want %+v", got, endpoint)
	}
	// A CLI start that read the old settings must not open the old port after the edit.
	if _, lock, err := ServedEndpointCredentialsForPort(filepath.Dir(api.Store.path), nil, endpoint.ID, 1080); !errors.Is(err, ErrEndpointPortChanged) || lock != nil {
		t.Fatalf("stale listener plan: lock %v, error %v", lock, err)
	}
}

func TestEndpointCreateRechecksStoreAfterSigning(t *testing.T) {
	api := desktopTestAPI(t)
	profile, err := api.Store.CreateProfile("Credentials")
	if err != nil {
		t.Fatal(err)
	}
	entered, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(release)
	handler := DesktopEndpointHandler(api.Store, api.Handler(), func(ctx context.Context, _ string) (LabSigner, error) {
		close(entered)
		select {
		case <-resume:
			return newSeedSigner(), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/endpoints", strings.NewReader(fmt.Sprintf(
		`{"name":"Signed","protocol":"socks5","profile_id":%q,"port":1080,"authentication":{"mode":"random"}}`, profile.ID)))
	request.Header.Set("Content-Type", "application/json")
	reply := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { handler.ServeHTTP(reply, request); close(done) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("signing did not start")
	}

	created := make(chan error, 1)
	go func() {
		_, err := api.Store.CreateEndpoint("Other", ProxyProtocolSOCKS5, profile.ID, 1080)
		created <- err
	}()
	select {
	case err := <-created:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("signing blocked the store")
	}
	release()
	<-done
	if reply.Code != http.StatusConflict || len(api.Store.Endpoints()) != 1 {
		t.Fatalf("creation did not recheck the port: %d %s", reply.Code, reply.Body)
	}
	files, err := os.ReadDir(filepath.Join(filepath.Dir(api.Store.path), endpointCredentialDir))
	if err != nil || len(files) != 0 {
		t.Fatalf("rejected creation left credentials: %v, %v", files, err)
	}
}

func TestDesktopCreatesEndpointsWithRandomAndCustomCredentials(t *testing.T) {
	api := desktopTestAPI(t)
	profile, err := api.Store.CreateProfile("Credential test")
	if err != nil {
		t.Fatal(err)
	}
	signer := newSeedSigner()
	handler := DesktopEndpointHandler(api.Store, api.Handler(), func(context.Context, string) (LabSigner, error) {
		return signer, nil
	})
	makeRequest := func(name, protocol string, port int, auth string) string {
		return fmt.Sprintf(`{"method":"POST","path":"/endpoints","body":{"name":%q,"protocol":%q,"profile_id":%q,"port":%d,"authentication":%s}}`,
			name, protocol, profile.ID, port, auth)
	}
	custom := EndpointCredentials{Username: "manual-user", Password: "a local secret: ✓"}
	replies := desktopExchange(t, handler,
		makeRequest("Random", ProxyProtocolSOCKS5, 1080, `{"mode":"random"}`),
		makeRequest("Custom", ProxyProtocolHTTPConnect, 8080, fmt.Sprintf(`{"mode":"custom","username":%q,"password":%q}`, custom.Username, custom.Password)),
		makeRequest("Invalid", ProxyProtocolSOCKS5, 1081, `{"mode":"custom","username":"invalid:user","password":"x"}`),
		makeRequest("Malformed", ProxyProtocolSOCKS5, 1082, fmt.Sprintf(`{"mode":"custom","username":"u",%q:"x"}`, custom.Password)))
	for i, status := range []int{http.StatusCreated, http.StatusCreated, http.StatusBadRequest, http.StatusBadRequest} {
		if replies[i].Status != status {
			t.Fatalf("creation reply %d: HTTP %d", i, replies[i].Status)
		}
		if bytes.Contains(replies[i].Body, []byte(custom.Password)) {
			t.Fatal("creation response exposed the password")
		}
	}
	dir := filepath.Dir(api.Store.path)
	reloaded, err := NewStore(api.Store.path)
	if err != nil {
		t.Fatal(err)
	}
	var randomID, customID string
	for _, endpoint := range reloaded.Endpoints() {
		switch endpoint.Name {
		case "Random":
			randomID = endpoint.ID
		case "Custom":
			customID = endpoint.ID
		}
	}
	random, err := LoadEndpointCredentials(dir, signer, randomID)
	if err != nil || len(random.Username) != 16 || len(random.Password) != 32 {
		t.Fatalf("random credentials unavailable: %v", err)
	}
	sealed := readNonce(t, dir, customID)
	if !strings.HasPrefix(sealed, customCredentialPrefix) ||
		strings.Contains(sealed, custom.Username) || strings.Contains(sealed, custom.Password) {
		t.Fatal("the custom record was not encrypted")
	}
	state, err := os.ReadFile(api.Store.path)
	if err != nil || bytes.Contains(state, []byte(custom.Username)) || bytes.Contains(state, []byte(custom.Password)) {
		t.Fatalf("endpoint state contains credentials or could not be read: %v", err)
	}
	got, serving, err := ServedEndpointCredentials(dir, signer, customID)
	if err != nil || got != custom {
		t.Fatalf("listener did not receive the saved credentials: %v", err)
	}
	_ = serving.Close()
	otherKey := &seedSigner{private: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))}
	if _, err := LoadEndpointCredentials(dir, otherKey, customID); !errors.Is(err, ErrEndpointCredentialsDamaged) {
		t.Fatalf("accepted a different controller key: %v", err)
	}
	rotated, err := RotateEndpointCredentials(dir, signer, customID)
	if err != nil || rotated == custom || !credentialHex.MatchString(rotated.Password) {
		t.Fatalf("rotation did not replace the custom credentials: %v", err)
	}
}

func TestDesktopCreatesLoopbackEndpointWithoutAuthentication(t *testing.T) {
	api := desktopTestAPI(t)
	profile, err := api.Store.CreateProfile("Local proxy")
	if err != nil {
		t.Fatal(err)
	}
	handler := DesktopEndpointHandler(api.Store, api.Handler(), nil)
	request := fmt.Sprintf(`{"method":"POST","path":"/endpoints","body":{"name":"Local","protocol":"socks5","profile_id":%q,"port":1080,"authentication":{"mode":"none"}}}`, profile.ID)
	reply := desktopExchange(t, handler, request)[0]
	if reply.Status != http.StatusCreated {
		t.Fatalf("creation returned %d: %s", reply.Status, reply.Body)
	}
	dir := filepath.Dir(api.Store.path)
	reloaded, err := NewStore(api.Store.path)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := reloaded.Endpoints()[0]
	if !endpoint.NoAuthentication || endpoint.ListenHost != EndpointListenHost {
		t.Fatalf("unexpected saved endpoint: %+v", endpoint)
	}
	served, serving, err := ServedEndpointCredentialsForPort(dir, nil, endpoint.ID, endpoint.Port)
	if err != nil || served != (EndpointCredentials{NoAuthentication: true}) {
		t.Fatalf("listener setup: %+v %v", served, err)
	}
	defer serving.Close()
	if _, err := LoadEndpointCredentials(dir, nil, endpoint.ID); !errors.Is(err, ErrEndpointAuthenticationDisabled) {
		t.Fatalf("credentials could be read for an unauthenticated endpoint: %v", err)
	}
	if _, err := RotateEndpointCredentials(dir, nil, endpoint.ID); !errors.Is(err, ErrEndpointAuthenticationDisabled) {
		t.Fatalf("credentials could be rotated for an unauthenticated endpoint: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, endpointCredentialDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a credential record was created: %v", err)
	}
}

// desktopPipe is a desktop IPC session over pipes, as the supervisor holds it.
type desktopPipe struct {
	t       *testing.T
	input   *io.PipeWriter
	replies chan DesktopResponse
	served  chan error
}

func openDesktopPipe(t *testing.T, handler http.Handler) *desktopPipe {
	t.Helper()

	input, send := io.Pipe()
	answers, output := io.Pipe()
	p := &desktopPipe{t: t, input: send, replies: make(chan DesktopResponse, 64), served: make(chan error, 1)}

	go func() {
		p.served <- ServeDesktopIPC(input, output, handler)
		output.Close()
	}()

	go func() {
		defer close(p.replies)

		decoder := json.NewDecoder(answers)
		for {
			var reply DesktopResponse
			if decoder.Decode(&reply) != nil {
				return
			}

			p.replies <- reply
		}
	}()

	t.Cleanup(func() { send.Close() })

	return p
}

func (p *desktopPipe) send(request DesktopRequest) {
	p.t.Helper()

	request.Version = desktopIPCVersion
	if request.Body == nil {
		request.Body = json.RawMessage("null")
	}

	line, _ := json.Marshal(request)
	if _, err := p.input.Write(append(line, '\n')); err != nil {
		p.t.Fatal(err)
	}
}

func (p *desktopPipe) reply() DesktopResponse {
	p.t.Helper()

	select {
	case reply, ok := <-p.replies:
		if !ok {
			p.t.Fatal("the session ended")
		}

		if reply.Version != desktopIPCVersion {
			p.t.Fatalf("reply version %d", reply.Version)
		}

		return reply
	case <-time.After(5 * time.Second):
		p.t.Fatal("no reply")
	}

	return DesktopResponse{}
}

func (p *desktopPipe) noReplyWithin(wait time.Duration) {
	p.t.Helper()

	select {
	case reply := <-p.replies:
		p.t.Fatalf("unexpected reply %+v", reply)
	case <-time.After(wait):
	}
}

// end closes the input and returns what ServeDesktopIPC did.
func (p *desktopPipe) end() error {
	p.t.Helper()
	p.input.Close()

	select {
	case err := <-p.served:
		return err
	case <-time.After(5 * time.Second):
		p.t.Fatal("the session did not end")
	}

	return nil
}

// desktopExchange sends each request once the one before it is answered, as the app's awaited calls
// do: replies come back as they finish, so only this keeps a write visible to the read after it.
// Each line is a request without version or ID.
func desktopExchange(t *testing.T, handler http.Handler, lines ...string) []DesktopResponse {
	t.Helper()

	p := openDesktopPipe(t, handler)
	replies := make([]DesktopResponse, 0, len(lines))

	for i, line := range lines {
		var request DesktopRequest
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatalf("request %q: %v", line, err)
		}

		request.ID = uint64(i + 1)
		p.send(request)

		if reply := p.reply(); reply.ID != request.ID {
			t.Fatalf("reply to %q: %+v", line, reply)
		} else {
			replies = append(replies, reply)
		}
	}

	if err := p.end(); err != nil {
		t.Fatal(err)
	}

	return replies
}

func TestDesktopIPC(t *testing.T) {
	api := desktopTestAPI(t)

	replies := desktopExchange(t, api.Handler(),
		`{"method":"POST","path":"/profiles","body":{"name":"Desktop Test"}}`,
		`{"method":"GET","path":"/profiles","body":null}`,
		`{"method":"POST","path":"/endpoints/example/start","body":null}`,
	)

	for i, want := range []int{201, 200, 403} {
		if reply := replies[i]; reply.Status != want {
			t.Fatalf("reply %d: got status %d, want %d", i, reply.Status, want)
		}
	}

	if len(api.Store.Profiles()) != 1 {
		t.Fatal("profile was not persisted")
	}
}

func TestDesktopIPCRefusesProfileDelete(t *testing.T) {
	api := desktopTestAPI(t)

	profile, err := api.Store.CreateProfile("Desktop Delete")
	if err != nil {
		t.Fatal(err)
	}

	reply := desktopExchange(t, api.Handler(), `{"method":"DELETE","path":"/profiles/`+profile.ID+`","body":null}`)[0]
	if reply.Status != http.StatusForbidden || !strings.Contains(string(reply.Body), "IPC_OPERATION_DENIED") ||
		len(api.Store.Profiles()) != 1 {
		t.Fatalf("delete through IPC: %d %s", reply.Status, reply.Body)
	}
}

func TestDesktopIPCRename(t *testing.T) {
	api := desktopTestAPI(t)

	profile, err := api.Store.CreateProfile("Desktop Rename")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := api.Store.CreateProfile("Taken"); err != nil {
		t.Fatal(err)
	}

	path := `"path":"/profiles/` + profile.ID + `"`
	replies := desktopExchange(t, DesktopProfileHandler(api.Store, api.Handler(), nil),
		`{"method":"PATCH",`+path+`,"body":{"name":"Renamed"}}`,
		`{"method":"PATCH",`+path+`,"body":{"name":"taken"}}`,
		`{"method":"PATCH",`+path+`,"body":{"name":"Again","id":"profile_0123456789abcdef"}}`,
		`{"method":"PATCH","path":"/profiles/profile_0123456789abcdef","body":{"name":"Missing"}}`,
	)

	for i, want := range []int{200, 409, 400, 404} {
		if reply := replies[i]; reply.Status != want {
			t.Fatalf("reply %d: %d %s", i, reply.Status, reply.Body)
		}
	}

	reloaded, err := NewStore(api.Store.path)
	if err != nil {
		t.Fatal(err)
	}

	found := false
	for _, p := range reloaded.Profiles() {
		if p.ID == profile.ID {
			found = true
			if p.Name != "Renamed" || !p.CreatedAt.Equal(profile.CreatedAt) || p.Status != profile.Status {
				t.Fatalf("renamed profile: %+v", p)
			}
		}
	}

	if !found {
		t.Fatal("renamed profile missing")
	}

	// A profile may keep its own name, in another case.
	if renamed, err := api.Store.RenameProfile(profile.ID, "RENAMED"); err != nil || renamed.Name != "RENAMED" {
		t.Fatalf("own name: %+v %v", renamed, err)
	}

	// An unknown ID is not found, whatever the name.
	if _, err := api.Store.RenameProfile("profile_0123456789abcdef", "Taken"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown profile: %v", err)
	}
}

func TestDesktopIPCDeniedRoutes(t *testing.T) {
	api := desktopTestAPI(t)

	profile, err := api.Store.CreateProfile("Kept")
	if err != nil {
		t.Fatal(err)
	}

	for _, route := range [][2]string{
		{"POST", "/endpoints/proxy_0123456789abcdef/start"},
		{"get", "/profiles"},
		{"GET", "/profiles?all=1"},
		{"GET", "/api/v1/profiles"},
		{"GET", ""},
		{"PUT", "/profiles"},
		{"PATCH", "/profiles/profile_xyz"},
		{"PATCH", "/profiles"},
		{"PATCH", "/profiles/" + profile.ID + "/"},
		{"PATCH", "/endpoints/proxy_xyz"},
		{"PATCH", "/endpoints/proxy_0123456789abcdef/credentials"},
		{"DELETE", "/profiles/" + profile.ID},
		{"DELETE", "/profiles/profile_xyz"},
		{"DELETE", "/profiles/../endpoints"},
		{"DELETE", "/profiles/" + profile.ID + "/"},
		{"DELETE", "/endpoints/" + profile.ID},
		{"POST", "/profiles/"},
		{"GET /profiles HTTP/1.1\r\n", "/profiles"},
		{"GET", "/profiles?offset=0&limit=2"},
		{"GET", "/profiles?limit=02&offset=0"},
		{"GET", "/profiles?limit=2&offset=0&all=1"},
		{"GET", "/profiles?limit=2&offset=0#x"},
		{"GET", "/agents?limit=2&offset=0"},
		{"DELETE", "/profiles?limit=2&offset=0"},
		{"POST", "/runtime-config"},
		{"DELETE", "/runtime-config"},
		{"GET", "/runtime-config/"},
		{"GET", "/runtime-config?limit=2&offset=0"},
		{"GET", "/runtime-configs"},
		{"GET", "/operations/op_0000000000000000000000000000000X"},
		{"GET", "/operations/op_00000000000000000000000000000000/"},
		{"GET", "/operations/../profiles"},
		{"GET", "/operations?limit=2&offset=0"},
		{"POST", "/operations/op_00000000000000000000000000000000"},
		{"DELETE", "/operations/op_00000000000000000000000000000000"},
		{"PUT", "/operations"},
		{"GET", "/snapshot"},
		{"POST", "/runtime-status"},
		{"POST", "/routes"},
		{"POST", "/runtime-targets"},
		{"GET", "/runtime-targets?x=1"},
		{"GET", "/routes?profile_id=x"},
		{"GET", "/routes/x"},
		{"GET", "/managed-tunnels"},
		{"GET", "/reservations"},
		{"GET", "/lease-status"},
		{"DELETE", "/reservations"},
		{"GET", "/reservations/reservation_00000000000000000000000000000001"},
		{"POST", "/endpoint-status"},
		{"GET", "/endpoint-status?limit=2&offset=0"},
		{"GET", "/endpoint-status/proxy_0123456789abcdef"},
		{"GET", "/endpoints/proxy_0123456789abcdef"},
		{"GET", "/endpoints/proxy_0123456789abcdef/start"},
		{"GET", "/endpoints/proxy_x/credentials"},
		{"GET", "/endpoints/proxy_0123456789abcdef/credentials/"},
		{"GET", "/endpoints/proxy_0123456789abcdef/credentials?rotate=1"},
		{"GET", "/endpoints/../profiles/credentials"},
		{"POST", "/endpoints/proxy_0123456789abcdef/credentials"},
		{"DELETE", "/endpoints/proxy_0123456789abcdef/credentials"},
		{"PUT", "/profiles/" + profile.ID},
		{"PUT", "/profiles/profile_xyz/recovery"},
		{"PUT", "/profiles/" + profile.ID + "/recovery/"},
		{"PUT", "/profiles/../endpoints/recovery"},
		{"PUT", "/endpoints/proxy_0123456789abcdef/recovery"},
		{"GET", "/profiles/" + profile.ID + "/recovery"},
		{"POST", "/recovery-policies"},
		{"GET", "/recovery-policies?limit=2&offset=0"},
		{"GET", "/metrics/history?range=week"},
		{"GET", "/metrics/history?range=live&range=day"},
		{"GET", "/metrics/history?limit=2&offset=0"},
		{"GET", "/metrics?range=live"},
		{"GET", "/events?after=-1"},
		{"GET", "/events?after=01"},
		{"GET", "/events?after=12345678901234567890"},
		{"GET", "/events?after=1&level=error"},
		{"GET", "/dashboard?limit=2&offset=0"},
		{"POST", "/events"},
		{"DELETE", "/events"},
		{"GET", "/diagnostics/"},
		{"GET", "/topology/nodes"},
	} {
		line, _ := json.Marshal(DesktopRequest{Method: route[0], Path: route[1], Body: json.RawMessage("null")})
		reply := desktopExchange(t, api.Handler(), string(line))[0]

		var body struct {
			Error apiError `json:"error"`
		}

		if reply.Status != 403 || json.Unmarshal(reply.Body, &body) != nil || body.Error.Code != "IPC_OPERATION_DENIED" {
			t.Fatalf("%q %q was not denied: %d %s", route[0], route[1], reply.Status, reply.Body)
		}
	}

	if len(api.Store.Profiles()) != 1 {
		t.Fatal("a denied request changed the store")
	}
}

func TestDesktopIPCEndsOnMalformedRequest(t *testing.T) {
	api := desktopTestAPI(t)

	for name, line := range map[string]string{
		"not JSON":      `GET /profiles`,
		"unknown field": `{"version":2,"id":1,"method":"GET","path":"/profiles","body":null,"admin":true}`,
		"trailing data": `{"version":2,"id":1,"method":"GET","path":"/profiles","body":null} {}`,
		"repeated key":  `{"version":2,"id":1,"method":"GET","path":"/profiles","Method":"POST","body":null}`,
		"version 1":     `{"version":1,"method":"GET","path":"/profiles","body":null}`,
		"version 1, ID": `{"version":1,"id":1,"method":"GET","path":"/profiles","body":null}`,
		"no ID":         `{"version":2,"method":"GET","path":"/profiles","body":null}`,
		"ID 0":          `{"version":2,"id":0,"method":"GET","path":"/profiles","body":null}`,
		"negative ID":   `{"version":2,"id":-1,"method":"GET","path":"/profiles","body":null}`,
		"oversized":     `{"version":2,"id":1,"method":"POST","path":"/profiles","body":{"name":"` + strings.Repeat("x", maxDesktopRequest) + `"}}`,
	} {
		input := strings.NewReader(line + "\n" + `{"version":2,"id":2,"method":"GET","path":"/profiles","body":null}` + "\n")

		var output bytes.Buffer

		if err := ServeDesktopIPC(input, &output, api.Handler()); err == nil || output.Len() != 0 {
			t.Fatalf("%s: accepted (%v), %d bytes of output", name, err, output.Len())
		}
	}

	if len(api.Store.Profiles()) != 0 {
		t.Fatal("a malformed request changed the store")
	}
}

func TestDesktopIPCClearsEachLine(t *testing.T) {
	for name, text := range map[string]string{
		"answered":  `{"version":2,"id":1,"method":"GET","path":"/profiles","body":null}`,
		"malformed": `{"version":2,"id":1,"method":"GET","path":"/profiles","body":null,"admin":true}`,
		"trailing":  `{"version":2,"id":1,"method":"GET","path":"/profiles","body":null} {"config":"secret"}`,
		"version 1": `{"version":1,"method":"POST","path":"/profiles","body":{"config":"secret"}}`,
	} {
		line := []byte(text)

		request, _ := decodeDesktopLine(line)
		clear(request.Body)

		if !bytes.Equal(line, make([]byte, len(line))) {
			t.Fatalf("%s: line kept", name)
		}
	}
}

func TestDesktopIPCRefusesRepeatedKeys(t *testing.T) {
	for name, text := range map[string]string{
		"path":        `{"version":2,"id":1,"method":"GET","path":"/profiles","path":"/runtime-targets","body":null}`,
		"folded path": `{"version":2,"id":1,"method":"GET","path":"/profiles","Path":"/runtime-targets","body":null}`,
		"body":        `{"version":2,"id":1,"method":"POST","path":"/profiles","body":{"name":"One"},"body":null}`,
	} {
		line := []byte(text)
		request, err := decodeDesktopLine(line)
		if err == nil || request.Body != nil || !bytes.Equal(line, make([]byte, len(line))) {
			t.Errorf("%s: %+v, %v", name, request, err)
		}
	}

	// A body's own keys are its handler's to refuse, for that request alone.
	for name, text := range map[string]string{
		"in the body": `{"version":2,"id":1,"method":"POST","path":"/profiles","body":{"name":"One","Name":"Two"}}`,
		"nested":      `{"version":2,"id":1,"method":"POST","path":"/profiles","body":{"route":{"topology":"a","topology":"b"}}}`,
		"distinct":    `{"version":2,"id":1,"method":"POST","path":"/profiles","body":{"name":"a \"name\": \\","items":[{"name":1},{"name":2}],"route":{"name":3}}}`,
	} {
		request, err := decodeDesktopLine([]byte(text))
		if err != nil || request.Path != "/profiles" || len(request.Body) == 0 {
			t.Errorf("%s: %+v, %v", name, request, err)
		}
	}
}

func TestDesktopIPCAnswersARepeatedBodyKey(t *testing.T) {
	api := desktopTestAPI(t)

	replies := desktopExchange(t, api.Handler(),
		`{"method":"POST","path":"/profiles","body":{"name":"One","Name":"Two"}}`,
		`{"method":"GET","path":"/profiles","body":null}`,
	)

	if replies[0].Status != http.StatusBadRequest || replies[1].Status != http.StatusOK || len(api.Store.Profiles()) != 0 {
		t.Fatalf("replies %d %s, %d; profiles %d", replies[0].Status, replies[0].Body, replies[1].Status, len(api.Store.Profiles()))
	}
}

func TestDesktopIPCSlowGetHoldsNoOther(t *testing.T) {
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/runtime-targets" {
			<-release
		}

		respond(w, http.StatusOK, map[string]string{"path": r.URL.Path})
	})

	p := openDesktopPipe(t, handler)
	p.send(DesktopRequest{ID: 7, Method: http.MethodGet, Path: "/runtime-targets"})
	p.send(DesktopRequest{ID: 8, Method: http.MethodGet, Path: "/health"})

	if reply := p.reply(); reply.ID != 8 || !strings.Contains(string(reply.Body), "/api/v1/health") {
		t.Fatalf("first reply: %+v", reply)
	}

	close(release)

	if reply := p.reply(); reply.ID != 7 || !strings.Contains(string(reply.Body), "/api/v1/runtime-targets") {
		t.Fatalf("second reply: %+v", reply)
	}

	if err := p.end(); err != nil {
		t.Fatal(err)
	}
}

// Changes, a credentials read included, run one at a time, as every request did before IDs; other
// GETs pass meanwhile.
func TestDesktopIPCChangesOneAtATime(t *testing.T) {
	var changing, most atomic.Int32

	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || strings.HasSuffix(r.URL.Path, "/credentials") {
			now := changing.Add(1)
			for {
				seen := most.Load()
				if now <= seen || most.CompareAndSwap(seen, now) {
					break
				}
			}

			<-release
			changing.Add(-1)
		}

		respond(w, http.StatusOK, nil)
	})

	p := openDesktopPipe(t, handler)
	p.send(DesktopRequest{ID: 1, Method: http.MethodPost, Path: "/profiles"})
	p.send(DesktopRequest{ID: 2, Method: http.MethodGet, Path: "/endpoints/proxy_0123456789abcdef/credentials"})
	p.send(DesktopRequest{ID: 3, Method: http.MethodDelete, Path: "/endpoints/proxy_0123456789abcdef"})
	p.send(DesktopRequest{ID: 4, Method: http.MethodGet, Path: "/health"})

	if reply := p.reply(); reply.ID != 4 {
		t.Fatalf("the GET waited: %+v", reply)
	}

	p.noReplyWithin(100 * time.Millisecond)
	close(release)

	got := map[uint64]bool{p.reply().ID: true, p.reply().ID: true, p.reply().ID: true}
	if !got[1] || !got[2] || !got[3] || most.Load() != 1 {
		t.Fatalf("replies %v, at most %d changes at once", got, most.Load())
	}

	if err := p.end(); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopIPCWaitsPastItsCap(t *testing.T) {
	var started atomic.Int32

	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started.Add(1)
		<-release
		respond(w, http.StatusOK, nil)
	})

	p := openDesktopPipe(t, handler)
	for id := range maxDesktopInFlight + 1 {
		p.send(DesktopRequest{ID: uint64(id + 1), Method: http.MethodGet, Path: "/health"})
	}

	waitFor := func(want int32) {
		t.Helper()

		for deadline := time.Now().Add(5 * time.Second); started.Load() != want; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d started, want %d", started.Load(), want)
			}
		}
	}

	waitFor(maxDesktopInFlight)
	time.Sleep(100 * time.Millisecond)

	if started.Load() != maxDesktopInFlight {
		t.Fatalf("%d running past the cap", started.Load())
	}

	release <- struct{}{}
	p.reply()
	waitFor(maxDesktopInFlight + 1)
	close(release)

	for range maxDesktopInFlight {
		p.reply()
	}

	if err := p.end(); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopIPCAnswersWhatRunsAtEOF(t *testing.T) {
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		respond(w, http.StatusOK, nil)
	})

	p := openDesktopPipe(t, handler)
	p.send(DesktopRequest{ID: 1, Method: http.MethodPost, Path: "/profiles"})
	p.input.Close()

	select {
	case err := <-p.served:
		t.Fatalf("ended with a request running: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)

	if reply := p.reply(); reply.ID != 1 {
		t.Fatalf("reply: %+v", reply)
	}

	if err := p.end(); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopIPCStartsShutdownBeforeWaitingForReplies(t *testing.T) {
	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	started := make(chan struct{})
	stopped := make(chan struct{})
	replied := make(chan error, 1)
	ended := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-stopped
		replied <- r.Context().Err()
		respond(w, http.StatusOK, nil)
	})
	go func() {
		ended <- ServeDesktopIPCWithShutdown(input, io.Discard, handler, func() { close(stopped) })
	}()
	if _, err := io.WriteString(writer, `{"version":2,"id":1,"method":"GET","path":"/health"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	<-started
	_ = writer.Close()
	select {
	case err := <-replied:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("request context: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not start while an IPC request was running")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}

// A reply that is not JSON ends the session while the desktop still holds its pipe open.
func TestDesktopIPCEndsOnAReplyItCannotSend(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not JSON"))
	})

	p := openDesktopPipe(t, handler)
	p.send(DesktopRequest{ID: 1, Method: http.MethodGet, Path: "/health"})

	select {
	case err := <-p.served:
		if err == nil {
			t.Fatal("ended without an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the session went on")
	}

	if reply, ok := <-p.replies; ok {
		t.Fatalf("replied: %+v", reply)
	}
}

func TestControllerWriterLock(t *testing.T) {
	root := t.TempDir()

	first, err := LockControllerStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	second, err := LockControllerStore(root)
	if err == nil {
		second.Close()
		t.Fatal("second writer was accepted")
	}

	if !errors.Is(err, ErrControllerRunning) {
		t.Fatalf("second writer refused with %v", err)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	third, err := LockControllerStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer third.Close()
}

func TestDesktopIPCOversizedReply(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/profiles" {
			respond(w, 200, map[string]any{"items": strings.Repeat("x", maxDesktopReply)})
			return
		}

		respond(w, 200, map[string]any{"status": "ready"})
	})

	replies := desktopExchange(t, handler, `{"method":"GET","path":"/profiles","body":null}`,
		`{"method":"GET","path":"/health","body":null}`)

	var body struct {
		Error apiError `json:"error"`
	}

	if replies[0].Status != 500 || json.Unmarshal(replies[0].Body, &body) != nil ||
		body.Error.Code != "IPC_REPLY_TOO_LARGE" || replies[1].Status != 200 {
		t.Fatalf("oversized reply: %d %s, then %d", replies[0].Status, replies[0].Body, replies[1].Status)
	}
}

func TestDesktopIPCListPages(t *testing.T) {
	api := desktopTestAPI(t)

	for i := range 5 {
		if _, err := api.Store.CreateProfile(fmt.Sprintf("Paged %d", i)); err != nil {
			t.Fatal(err)
		}
	}

	var lines []string
	for _, path := range []string{
		"/profiles?limit=2&offset=0",
		"/profiles?limit=2&offset=4",
		"/profiles?limit=2&offset=9",
		"/profiles",
		"/discovery",
	} {
		lines = append(lines, fmt.Sprintf(`{"method":"GET","path":%q,"body":null}`, path))
	}

	replies := desktopExchange(t, api.Handler(), lines...)

	for i, want := range []struct {
		items int
		next  any
	}{{2, float64(2)}, {1, nil}, {0, nil}, {5, nil}} {
		var page struct {
			Items []RoutingProfile `json:"items"`
			Next  any              `json:"next_offset"`
		}

		if replies[i].Status != 200 || json.Unmarshal(replies[i].Body, &page) != nil ||
			len(page.Items) != want.items || page.Next != want.next {
			t.Fatalf("page %d: %d %s", i, replies[i].Status, replies[i].Body)
		}
	}

	var discovery struct {
		Agents  []AgentStatus      `json:"agents"`
		Tunnels []DiscoveredTunnel `json:"tunnels"`
	}

	if replies[4].Status != 200 || json.Unmarshal(replies[4].Body, &discovery) != nil ||
		discovery.Agents == nil || discovery.Tunnels == nil {
		t.Fatalf("discovery: %d %s", replies[4].Status, replies[4].Body)
	}
}

func TestListPageRefusals(t *testing.T) {
	api := desktopTestAPI(t)
	handler := api.Handler()

	for _, query := range []string{
		"limit=0&offset=0", "limit=501&offset=0", "limit=2&offset=-1", "limit=2", "offset=0",
		"limit=abc&offset=0", "limit=2&offset=0&extra=1", "limit=2&limit=3&offset=0",
		"%zz", "&", "limit=2&offset=0&%zz", "limit=2;offset=0",
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/endpoints?"+query, nil))

		if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "BAD_PAGE") {
			t.Fatalf("%s: %d %s", query, recorder.Code, recorder.Body.String())
		}
	}
}

func TestHTTPAPIHasNoDesktopOperations(t *testing.T) {
	api := desktopTestAPI(t)

	profile, err := api.Store.CreateProfile("Kept")
	if err != nil {
		t.Fatal(err)
	}

	for _, route := range [][2]string{
		{"GET", "/operations"}, {"POST", "/operations"}, {"GET", "/operations/op_00000000000000000000000000000000"},
		{"GET", "/runtime-status"}, {"GET", "/runtime-targets"}, {"GET", "/routes"}, {"GET", "/endpoint-status"},
		{"GET", "/endpoints/proxy_0123456789abcdef/credentials"},
		{"PATCH", "/profiles/" + profile.ID},
		{"GET", "/recovery-policies"}, {"PUT", "/profiles/" + profile.ID + "/recovery"},
		{"GET", "/shell-snapshot"},
	} {
		req := httptest.NewRequest(route[0], "http://127.0.0.1/api/v1"+route[1], strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")

		rec := httptest.NewRecorder()
		api.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: %d", route[0], route[1], rec.Code)
		}
	}
}

func TestDesktopRoutesAllowed(t *testing.T) {
	for _, route := range [][2]string{
		{"GET", "/runtime-targets"},
		{"GET", "/endpoint-status"},
		{"GET", "/endpoints/proxy_0123456789abcdef/credentials"},
		{"DELETE", "/endpoints/proxy_0123456789abcdef"},
		{"POST", "/endpoints"},
		{"GET", "/recovery-policies"},
		{"PUT", "/profiles/profile_0123456789abcdef/recovery"},
		{"GET", "/dashboard"},
		{"GET", "/topology"},
		{"GET", "/metrics"},
		{"GET", "/metrics/history"},
		{"GET", "/metrics/history?range=live"},
		{"GET", "/metrics/history?range=hour"},
		{"GET", "/metrics/history?range=day"},
		{"GET", "/ip-status"},
		{"GET", "/events"},
		{"GET", "/events?after=0"},
		{"GET", "/events?after=1234567890123456789"},
		{"GET", "/diagnostics"},
		{"GET", "/shell-snapshot"},
	} {
		if !desktopRouteAllowed(route[0], route[1]) {
			t.Errorf("%s %s refused", route[0], route[1])
		}
	}
}
