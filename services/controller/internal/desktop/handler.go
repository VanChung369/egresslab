package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/desktop/telemetry"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// Start is called by the -desktop controller only; the HTTP API has none of this.
func Start(ctx context.Context, dataDir string, store *control.Store, base http.Handler) (http.Handler, func(context.Context) error) {
	ctx, cancel := context.WithCancel(ctx)
	// A nil *Store in the interface would pass every nil check.
	var profiles profileStore
	if store != nil {
		profiles = store
		base = control.DesktopEndpointHandler(store, base, endpointCredentialSigner)
	}

	gate := &sync.Mutex{}

	obs := &observability{events: newEventLog(time.Now), ips: &ipHistory{}, startedAt: time.Now().UTC(), interval: time.Second}
	obs.events.emit(LevelInfo, EventControllerStarted, Event{})

	observer := newRuntimeObserver(dataDir, gate, time.Now)
	observer.events = obs.events

	engine := newLabEngine(dataDir, labops.Deps{
		OpenKeys:        keystore.Open,
		Now:             time.Now,
		ReservationRoot: labops.DefaultReservationRoot,
	}, profiles)

	engine.endpoints.record = newServedRecord(dataDir)
	engine.endpoints.events = obs.events
	engine.endpoints.reportLost()
	engine.ips = obs.ips

	// Counters are read from the registry only: no helper command and no file per sample.
	obs.collector = telemetry.NewCollector(func() (time.Time, []telemetry.Reading) {
		return engine.endpoints.readings(time.Now)
	}, obs.interval)
	go obs.collector.Run(ctx)

	manager := newManagerContext(ctx, dataDir, engine, gate, time.Now, observer.Refresh, obs.events, obs.ips)
	observer.after = manager.RefreshRoutes

	engine.gate, engine.tracker = gate, manager.track

	go observer.run(ctx)

	handler := newHandler(manager, observer, endpointAccess{dataDir: dataDir, registry: engine.endpoints, openKeys: keystore.OpenContext,
		credentialsWait: control.EndpointCredentialRequestTimeout, policies: engine.policies, profiles: profiles}, machineTargets(), obs, base)
	return handler, func(shutdownCtx context.Context) error {
		return shutdown(shutdownCtx, cancel, engine, manager)
	}
}

// shutdown cancels the operations, recoveries and listeners, and waits for them only within ctx.
func shutdown(ctx context.Context, cancel context.CancelFunc, engine *labEngine, manager *Manager) error {
	cancel()
	return errors.Join(engine.endpoints.shutdown(ctx), manager.await(ctx))
}

func endpointCredentialSigner(ctx context.Context, dataDir string) (control.LabSigner, error) {
	keys, err := keystore.OpenContext(ctx, dataDir)
	if err != nil {
		return nil, err
	}
	_, err = keys.PublicKey()
	if errors.Is(err, keystore.ErrNoKey) {
		err = initializeEndpointKey(dataDir, keys)
		if errors.Is(err, keystore.ErrKeyExists) {
			_, err = keys.PublicKey()
		}
	}
	if err != nil {
		return nil, err
	}
	return keys, nil
}

var errKeyLost = errors.New("the controller key is missing, but stored endpoints have credentials made with it")

// initializeEndpointKey makes the controller key only while no stored endpoint has credentials: a new
// key would give those other passwords, or read them as damaged, without an error.
func initializeEndpointKey(dataDir string, keys keystore.KeyStore) error {
	made, err := control.StoredEndpointCredentialsExist(dataDir)
	if err != nil {
		return err
	}
	if made {
		return errKeyLost
	}

	return keys.Initialize()
}

// endpointAccess reads an endpoint's credentials only on its own request.
type endpointAccess struct {
	dataDir  string
	registry *endpointRegistry
	openKeys func(context.Context, string) (keystore.KeyStore, error)

	// credentialsWait bounds a credentials read well under the supervisor's 15 s per request: a
	// request it gives up on restarts the controller, and every listener with it.
	credentialsWait time.Duration

	policies *recoveryPolicies
	profiles profileStore
}

// profileOf is "" for an endpoint the store does not have.
// profileOf reads the file, as the deletion after it does: an endpoint added or reassigned by hand
// reports its own profile.
func (a endpointAccess) profileOf(endpointID string) (string, error) {
	if a.profiles == nil {
		return "", nil
	}

	if err := a.profiles.Reload(); err != nil {
		return "", labruntime.Errorf(CodeStateStore, "the endpoint store could not be read: "+err.Error())
	}

	for _, endpoint := range a.profiles.Endpoints() {
		if endpoint.ID == endpointID {
			return endpoint.ProfileID, nil
		}
	}

	return "", nil
}

func (a endpointAccess) profileIDs() []string {
	ids := []string{}

	for _, profile := range a.profiles.Profiles() {
		ids = append(ids, profile.ID)
	}

	return ids
}

const maxPolicyRequest = 1024

func decodePolicy(r *http.Request) (labops.RecoveryPolicy, error) {
	if !control.JSONContentType(r) {
		return labops.RecoveryPolicy{}, errInvalidRequest
	}

	var input struct {
		Enabled     *bool `json:"enabled"`
		SameIP      *bool `json:"same_ip"`
		MaxAttempts *int  `json:"max_attempts"`
	}

	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxPolicyRequest))
	if err != nil {
		return labops.RecoveryPolicy{}, errInvalidRequest
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&input); err != nil || input.Enabled == nil || input.SameIP == nil || input.MaxAttempts == nil {
		return labops.RecoveryPolicy{}, errInvalidRequest
	}

	if err := decoder.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) || control.RejectRepeatedKeys(data) != nil {
		return labops.RecoveryPolicy{}, errInvalidRequest
	}

	policy := labops.RecoveryPolicy{Enabled: *input.Enabled, SameIP: *input.SameIP, MaxAttempts: *input.MaxAttempts}
	if policy.Validate() != nil {
		return labops.RecoveryPolicy{}, errInvalidRequest
	}

	return policy, nil
}

type credentialsRead struct {
	credentials control.EndpointCredentials
	err         error
}

func (a endpointAccess) credentials(ctx context.Context, endpointID string) credentialsRead {
	keys, err := a.openKeys(ctx, a.dataDir)
	if err != nil {
		return credentialsRead{err: labruntime.Errorf(CodeKeysUnavailable, "the controller key could not be opened")}
	}

	credentials, err := control.LoadEndpointCredentialsContext(ctx, a.dataDir, keys, endpointID)
	if errors.Is(err, keystore.ErrNoKey) {
		if err = initializeEndpointKey(a.dataDir, keys); err == nil || errors.Is(err, keystore.ErrKeyExists) {
			credentials, err = control.LoadEndpointCredentialsContext(ctx, a.dataDir, keys, endpointID)
		}
	}

	if err != nil {
		return credentialsRead{err: credentialsReadError(err)}
	}

	return credentialsRead{credentials: credentials}
}

func credentialsReadError(err error) error {
	switch {
	case errors.Is(err, control.ErrNotFound):
		return labruntime.Errorf(CodeEndpointNotFound, "endpoint not found")
	case errors.Is(err, control.ErrEndpointAuthenticationDisabled), errors.Is(err, control.ErrEndpointNonceUnsynced):
		return endpointCredentialsError(err)
	}

	return labruntime.Errorf(CodeKeysUnavailable, "the endpoint's credentials could not be derived")
}

func newHandler(manager *Manager, observer *runtimeObserver, endpoints endpointAccess, targets runtimeTargets,
	obs *observability, base http.Handler) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/endpoint-status", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, endpoints.view(endpoints.current(manager.Snapshot())))
	})

	obs.routes(mux, manager, observer, endpoints)

	mux.HandleFunc("GET /api/v1/endpoints/{id}/credentials", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !control.ValidEndpointID(id) {
			fail(w, labruntime.Errorf(CodeEndpointNotFound, "endpoint not found"))
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), endpoints.credentialsWait)
		defer cancel()
		result := endpoints.credentials(ctx, id)
		if result.err != nil {
			fail(w, result.err)
			return
		}
		respond(w, http.StatusOK, result.credentials)
	})

	mux.HandleFunc("DELETE /api/v1/endpoints/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")

		if !endpoints.registry.whileIdle(id, func() {
			profileID, err := endpoints.profileOf(id)
			if err != nil {
				log.Printf("delete endpoint %q: %v", id, err)
				fail(w, err)
				return
			}

			reply := &statusWriter{ResponseWriter: w}
			base.ServeHTTP(reply, r)

			deleted := Event{EndpointID: id, ProfileID: profileID}

			switch {
			case reply.status >= 200 && reply.status < 300:
				endpoints.registry.forgetEndpoint(id)
				endpoints.registry.events.emit(LevelInfo, EventEndpointDeleted, deleted)
			case reply.errorCode() == control.CodeStateUnsynced:
				endpoints.registry.forgetEndpoint(id)
				// In force, not confirmed on disk: a crash could bring the endpoint back.
				deleted.ErrorCode = control.CodeStateUnsynced
				endpoints.registry.events.emit(LevelWarning, EventEndpointDeleted, deleted)
			}
		}) {
			fail(w, labruntime.Errorf(CodeEndpointActive, "the endpoint is starting or served; stop it first"))
		}
	})

	mux.HandleFunc("PATCH /api/v1/endpoints/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !endpoints.registry.whileIdle(r.PathValue("id"), func() { base.ServeHTTP(w, r) }) {
			fail(w, labruntime.Errorf(CodeEndpointActive, "the endpoint is starting or served; stop it first"))
		}
	})

	mux.HandleFunc("GET /api/v1/recovery-policies", func(w http.ResponseWriter, r *http.Request) {
		if endpoints.policies == nil || endpoints.profiles == nil {
			fail(w, labruntime.Errorf(CodeRecoveryPolicyUnavailable, "recovery policies are unavailable"))
			return
		}

		items, err := endpoints.policies.views(endpoints.profileIDs())
		if err != nil {
			fail(w, err)
			return
		}

		respond(w, http.StatusOK, map[string]any{"items": items})
	})

	// A profile's policy changes only while none of its endpoints is served: a supervisor keeps the
	// policy it started with.
	mux.HandleFunc("PUT /api/v1/profiles/{id}/recovery", func(w http.ResponseWriter, r *http.Request) {
		if endpoints.policies == nil || endpoints.profiles == nil {
			fail(w, labruntime.Errorf(CodeRecoveryPolicyUnavailable, "recovery policies are unavailable"))
			return
		}

		policy, err := decodePolicy(r)
		if err != nil {
			fail(w, errInvalidRequest)
			return
		}

		id := r.PathValue("id")
		ids := endpoints.profileIDs()

		if !slices.Contains(ids, id) {
			fail(w, labruntime.Errorf(CodeProfileNotFound, "profile not found"))
			return
		}

		if !endpoints.registry.whileProfileIdle(id, func() {
			err = endpoints.policies.set(id, policy, func(kept string) bool { return slices.Contains(ids, kept) })
		}) {
			fail(w, labruntime.Errorf(CodeEndpointActive, "the profile has a served endpoint; stop it first"))
			return
		}

		if err != nil {
			fail(w, err)
			return
		}

		respond(w, http.StatusOK, RecoveryPolicyView{ProfileID: id, RecoveryPolicy: policy})
	})

	mux.HandleFunc("GET /api/v1/runtime-status", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, observer.Snapshot())
	})

	mux.HandleFunc("GET /api/v1/runtime-targets", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, targets.view(r.Context()))
	})

	mux.HandleFunc("GET /api/v1/routes", func(w http.ResponseWriter, r *http.Request) {
		view := endpoints.current(manager.Snapshot()).View()
		view.TunnelImports = manager.tunnelImports()
		respond(w, http.StatusOK, view)
	})

	mux.HandleFunc("GET /api/v1/operations", func(w http.ResponseWriter, r *http.Request) {
		ops, err := manager.Operations()
		if err != nil {
			fail(w, err)
			return
		}

		respond(w, http.StatusOK, map[string]any{"items": ops})
	})

	mux.HandleFunc("GET /api/v1/operations/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !control.ValidDesktopOperationID(id) {
			fail(w, labruntime.Errorf(CodeOperationUnknown, "operation not found"))
			return
		}

		op, ok, err := manager.Operation(id)
		switch {
		case err != nil:
			fail(w, err)
		case !ok:
			fail(w, labruntime.Errorf(CodeOperationUnknown, "operation not found"))
		default:
			respond(w, http.StatusOK, op)
		}
	})

	mux.HandleFunc("POST /api/v1/operations", func(w http.ResponseWriter, r *http.Request) {
		request, err := decodeRequest(r)
		if err != nil {
			fail(w, errInvalidRequest)
			return
		}

		op, err := manager.Submit(request)
		if err != nil {
			clear(request.Config)
			fail(w, err)
			return
		}

		respond(w, http.StatusAccepted, op)
	})

	// Each part is what its own route answers, read through this same handler. None asks a helper or
	// takes the operation gate; they wait only on short locks and state-file reads and writes, so the
	// six in turn fit the supervisor's 15 s for one request.
	mux.HandleFunc("GET /api/v1/shell-snapshot", func(w http.ResponseWriter, r *http.Request) {
		parts := make(map[string]shellPart, len(shellParts))

		for _, part := range shellParts {
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1"+part.path, nil).WithContext(r.Context()))

			if read, ok := shellPartOf(reply); ok {
				parts[part.name] = read
			} else {
				log.Printf("shell snapshot: %s answered %d without JSON; left out", part.path, reply.Code)
			}
		}

		respond(w, http.StatusOK, map[string]any{"parts": parts})
	})

	mux.Handle("/", base)

	return mux
}

// maxOperationRequest fits an import's base64 config.
const maxOperationRequest = 24 * 1024

func decodeRequest(r *http.Request) (OperationRequest, error) {
	if !control.JSONContentType(r) {
		return OperationRequest{}, errInvalidRequest
	}

	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxOperationRequest))
	defer clear(data)

	if err != nil {
		return OperationRequest{}, err
	}

	// Before decoding: each decoded config is a new slice, and one a repeated key replaced is never cleared.
	if control.RejectRepeatedKeys(data) != nil {
		return OperationRequest{}, errInvalidRequest
	}

	var request OperationRequest

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&request); err != nil {
		clear(request.Config)
		return OperationRequest{}, err
	}

	if err := decoder.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		clear(request.Config)
		return OperationRequest{}, errInvalidRequest
	}

	return request, nil
}

// shellParts are the shell's periodic reads; the profiles page is the app's first.
var shellParts = []struct{ name, path string }{
	{"runtime_config", "/runtime-config"},
	{"runtime_status", "/runtime-status"},
	{"profiles", "/profiles?limit=200&offset=0"},
	{"routes", "/routes"},
	{"endpoint_status", "/endpoint-status"},
	{"operations", "/operations"},
}

type shellPart struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// shellPartOf leaves out a reply that is not JSON, which would void the whole snapshot; the app then
// reads that route itself. An empty body is null, as the desktop IPC passes it on.
func shellPartOf(reply *httptest.ResponseRecorder) (shellPart, bool) {
	body := reply.Body.Bytes()
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("null")
	}

	if !json.Valid(body) {
		return shellPart{}, false
	}

	return shellPart{Status: reply.Code, Body: body}, true
}

// statusWriter keeps the status a wrapped handler answered with and the start of an error reply.
type statusWriter struct {
	http.ResponseWriter
	status int
	failed []byte
}

const errorReplyPeek = 4 << 10

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}

	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	if w.status >= 400 {
		w.failed = append(w.failed, b[:max(0, min(len(b), errorReplyPeek-len(w.failed)))]...)
	}

	return w.ResponseWriter.Write(b)
}

// errorCode is an error reply's code, "" for any other reply or an unreadable one.
func (w *statusWriter) errorCode() string {
	var reply struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}

	if w.status < 400 || json.Unmarshal(w.failed, &reply) != nil {
		return ""
	}

	return reply.Error.Code
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// fail answers with the error's code; its message stays in the controller's log.
func fail(w http.ResponseWriter, err error) {
	code := labruntime.ErrorCode(err)

	status := http.StatusConflict

	switch code {
	case CodeInvalidRequest:
		status = http.StatusBadRequest
	case CodeOperationUnknown, CodeProfileNotFound, CodeEndpointNotFound:
		status = http.StatusNotFound
	case CodeOperationStore, CodeStateStore, CodeKeysUnavailable, CodeRecoveryPolicyUnavailable, labruntime.CodeInternal:
		status = http.StatusServiceUnavailable
	}

	respond(w, status, map[string]any{"error": map[string]string{"code": code, "message": message(code)}})
}

func message(code string) string {
	switch code {
	case CodeInvalidRequest:
		return "Invalid operation request"
	case CodeOperationActive:
		return "Another operation is queued or running"
	case CodeOperationStore:
		return "Operations are unavailable: their record could not be read or written"
	case CodeStateStore:
		return "Profiles and endpoints are unavailable: their file could not be read or written"
	case CodeOperationUnknown:
		return "Operation not found"
	case CodeProfileNotFound:
		return "Profile not found"
	case CodeProfileNotBound:
		return "Profile has no runtime binding"
	case CodeEndpointNotFound:
		return "Endpoint not found"
	case CodeCredentialsDisabled:
		return "This endpoint does not use login credentials"
	case CodeEndpointActive:
		return "The endpoint is served or the profile has a served endpoint; stop it first"
	case CodeKeysUnavailable:
		return "The controller key could not be opened"
	case CodeRecoveryPolicyUnavailable:
		return "Recovery policies could not be read or written"
	case CodeProfileRecovering:
		return "The profile's route is being recovered"
	case labruntime.CodeRuntimeUntrusted:
		return "Runtime is not trusted"
	default:
		return "Operation refused"
	}
}

func (a endpointAccess) view(snapshot Snapshot) EndpointView {
	storeCode := ""

	stored, err := storedEndpoints(a.dataDir)
	if err != nil {
		stored, storeCode = nil, CodeStateUnavailable
	}

	return a.registry.view(stored, storeCode, snapshot)
}

// current reads snapshot against the profiles held now, which a rename or a reload may have changed
// since its round.
func (a endpointAccess) current(snapshot Snapshot) Snapshot {
	if a.profiles == nil {
		return snapshot
	}

	topologies := map[string]string{}
	for _, profile := range a.profiles.Profiles() {
		topologies[profile.ID] = profile.Topology()
	}

	return snapshot.against(topologies)
}

func (a endpointAccess) profileNames() []profileName {
	names := []profileName{}

	if a.profiles != nil {
		for _, profile := range a.profiles.Profiles() {
			names = append(names, profileName{id: profile.ID, name: profile.Name})
		}
	}

	return names
}
