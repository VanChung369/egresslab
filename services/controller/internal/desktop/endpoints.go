package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/desktop/telemetry"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	EndpointStopped   = "stopped"
	EndpointStarting  = "starting"
	EndpointListening = "listening" // served, but the route could not be read
	EndpointReady     = "ready"
	EndpointDegraded  = "degraded" // served, but the route is not ready on the hold it serves
	EndpointFaulted   = "faulted"  // the listener ended on its own, or was lost

	EndpointRecovering = "recovering" // served; new clients are refused until its profile's route is replaced
	EndpointStopping   = "stopping"   // asked to stop; its clients are ending
)

const (
	CodeEndpointNotFound = "ENDPOINT_NOT_FOUND"
	CodeEndpointFailed   = "ENDPOINT_FAILED"
	CodeStateUnavailable = "STATE_UNAVAILABLE"
	CodeKeysUnavailable  = "KEYS_UNAVAILABLE"
	CodeCredentialsBusy  = "CREDENTIALS_BUSY"
)

// EndpointStatus is one stored endpoint as the app serves it: never its credentials.
type EndpointStatus struct {
	EndpointID    string     `json:"endpoint_id"`
	Name          string     `json:"name"`
	ProfileID     string     `json:"profile_id"`
	Protocol      string     `json:"protocol"`
	ListenHost    string     `json:"listen_host"`
	Port          int        `json:"port"`
	State         string     `json:"state"`
	ListenerID    string     `json:"listener_id,omitempty"` // one per start: a restarted endpoint's counters start again
	ReservationID string     `json:"reservation_id,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	ErrorCode     string     `json:"error_code,omitempty"`

	Metrics *labops.ProxyMetricsView `json:"metrics,omitempty"`
}

// EndpointView judges every served endpoint by the routes read at ObservedAt.
type EndpointView struct {
	ObservedAt *time.Time       `json:"observed_at,omitempty"`
	Items      []EndpointStatus `json:"items"`
	ErrorCode  string           `json:"error_code,omitempty"`
}

type endpointListener interface {
	ReservationID() string
	Serve(ctx context.Context, clientError func(error)) error
	Close() error
}

type measuredListener interface {
	Metrics() labops.ProxyMetricsView
}

// servedEndpoint keeps what the endpoint was when it was claimed, so it can still be shown and
// stopped once it is no longer stored or the store cannot be read.
type servedEndpoint struct {
	endpoint      control.ProxyEndpoint
	listenerID    string
	runtimeID     string // its route's runtime: a binding cannot change while an endpoint is served
	reservationID string // the hold found when the port was bound
	startedAt     time.Time
	serving       bool
	stopping      bool
	metrics       func() labops.ProxyMetricsView
	stop          context.CancelFunc
	done          chan struct{}
}

// endpointRegistry holds the listeners this controller serves and their profiles' routes. It has its
// own lock: no CONNECT and no status read waits for the operation gate.
type endpointRegistry struct {
	mu       sync.Mutex
	served   map[string]*servedEndpoint
	faults   map[string]string
	left     map[string]string // the profile of each endpoint whose listener ended; served is read first
	profiles map[string]*profileServe

	// Every supervisor whose goroutine runs, its profile's or one its profile's last endpoint ended.
	supervisors map[*profileSupervisor]struct{}

	record *servedRecord // nil: what is served is not recorded
	events *eventLog     // nil: nothing is recorded
}

func newEndpointRegistry() *endpointRegistry {
	return &endpointRegistry{served: map[string]*servedEndpoint{}, faults: map[string]string{}, left: map[string]string{},
		profiles: map[string]*profileServe{}, supervisors: map[*profileSupervisor]struct{}{}}
}

// reportLost marks what an earlier controller left served as lost: its listeners ended with it.
func (r *endpointRegistry) reportLost() {
	if r.record == nil {
		return
	}

	lost, err := r.record.takeLost()
	if err != nil {
		log.Print("served endpoints of an earlier controller unreadable: ", err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, id := range lost {
		r.faults[id] = CodeListenerLost
		r.events.emit(LevelError, EventEndpointLost, Event{EndpointID: id, ErrorCode: CodeListenerLost})
	}

	if len(lost) > 0 {
		log.Printf("%d endpoint(s) served by an earlier controller were lost with it", len(lost))
	}
}

// claim marks the endpoint as starting, so that nothing deletes it or starts it twice meanwhile.
func (r *endpointRegistry) claim(endpoint control.ProxyEndpoint) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.served[endpoint.ID]; ok {
		return labruntime.Errorf(CodeEndpointActive, "the endpoint is already served")
	}

	r.served[endpoint.ID] = &servedEndpoint{endpoint: endpoint}
	delete(r.faults, endpoint.ID)

	return nil
}

// whileIdle runs fn only while endpointID is neither starting nor served, and no start can claim it
// until fn returns.
func (r *endpointRegistry) whileIdle(endpointID string, fn func()) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.served[endpointID]; ok {
		return false
	}

	fn()

	return true
}

func (r *endpointRegistry) unclaim(endpointID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if s, ok := r.served[endpointID]; ok && !s.serving {
		delete(r.served, endpointID)
	}
}

func (r *endpointRegistry) serve(endpointID string, listener endpointListener, now time.Time) {
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})

	r.mu.Lock()
	s := r.served[endpointID]
	s.reservationID, s.startedAt, s.serving, s.stop, s.done = listener.ReservationID(), now, true, stop, done
	s.listenerID, s.runtimeID = newListenerID(), r.runtimeOfLocked(s.endpoint.ProfileID, endpointID)

	if measured, ok := listener.(measuredListener); ok {
		s.metrics = measured.Metrics
	}

	r.events.emit(LevelInfo, EventEndpointStarted, Event{EndpointID: endpointID, ProfileID: s.endpoint.ProfileID,
		RuntimeID: s.runtimeID, ReservationID: s.reservationID})
	r.mu.Unlock()

	go func() {
		defer close(done)

		err := listener.Serve(ctx, func(err error) {
			log.Printf("endpoint %s client: %s", endpointID, labruntime.ErrorCode(err))
		})

		// Still claimed until its route and record are gone, so a new start never meets either; it
		// reads as stopping meanwhile.
		r.mu.Lock()
		s.stopping = true
		ended := Event{EndpointID: endpointID, ProfileID: s.endpoint.ProfileID, RuntimeID: s.runtimeID,
			ReservationID: r.reservationOfLocked(s, endpointID)}
		r.mu.Unlock()

		r.leave(s.endpoint.ProfileID, endpointID)

		if r.record != nil {
			if err := r.record.remove(endpointID); err != nil {
				log.Printf("endpoint %s: stop not recorded: %v", endpointID, err)
			}
		}

		r.mu.Lock()
		delete(r.served, endpointID)
		r.left[endpointID] = s.endpoint.ProfileID

		switch {
		case err != nil && ctx.Err() == nil:
			r.faults[endpointID] = CodeEndpointFailed
			log.Printf("endpoint %s stopped: %s", endpointID, labruntime.ErrorCode(err))

			ended.ErrorCode = labruntime.ErrorCode(err)
			r.events.emit(LevelError, EventEndpointFailed, ended)
		case r.faults[endpointID] != "":
			// Ended by its profile: the route was lost, or its recovery stopped.
			ended.ErrorCode = r.faults[endpointID]
			r.events.emit(LevelWarning, EventEndpointStopped, ended)
		default:
			r.events.emit(LevelInfo, EventEndpointStopped, ended)
		}
		r.mu.Unlock()

		stop()
	}()
}

// signalStop asks every served listener of ids to stop at once: none takes a new client, and its
// clients end. It returns the listeners stopping and the IDs still starting.
func (r *endpointRegistry) signalStop(ids []string) ([]*servedEndpoint, []string) {
	stopping, starting := []*servedEndpoint{}, []string{}

	r.mu.Lock()
	for _, id := range ids {
		s, ok := r.served[id]

		switch {
		case !ok:
		case !s.serving:
			starting = append(starting, id)
		default:
			s.stopping = true
			stopping = append(stopping, s)
		}
	}
	r.mu.Unlock()

	for _, s := range stopping {
		s.stop()
	}

	return stopping, starting
}

// stopAll stops every listener of ids at once and waits for them together, up to wait: a slow one
// never keeps the others serving. What is not served has nothing to stop.
func (r *endpointRegistry) stopAll(ids []string, wait time.Duration) error {
	stopping, starting := r.signalStop(ids)

	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()

	late := []string{}

	for _, s := range stopping {
		// Once the wait is over, select would pick at random between an ended listener and the deadline.
		select {
		case <-s.done:
			continue
		default:
		}

		select {
		case <-s.done:
		case <-ctx.Done():
			late = append(late, s.endpoint.ID)
		}
	}

	switch {
	case len(late) > 0:
		return labruntime.Errorf(labruntime.CodeStateUncertain,
			"the clients of "+strings.Join(late, ", ")+" did not end in time")
	case len(starting) > 0:
		return labruntime.Errorf(CodeEndpointActive, strings.Join(starting, ", ")+" is starting")
	}

	return nil
}

func (r *endpointRegistry) active(endpointID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	_, ok := r.served[endpointID]

	return ok
}

// activeFor names an endpoint of profileID that is starting or served.
func (r *endpointRegistry) activeFor(profileID string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for id, s := range r.served {
		if s.endpoint.ProfileID == profileID {
			return id, true
		}
	}

	return "", false
}

func endpointItem(endpoint control.ProxyEndpoint) EndpointStatus {
	return EndpointStatus{EndpointID: endpoint.ID, Name: endpoint.Name, ProfileID: endpoint.ProfileID,
		Protocol: endpoint.Protocol, ListenHost: endpoint.ListenHost, Port: endpoint.Port, State: EndpointStopped}
}

// view lists every stored endpoint, or with storeCode (the store could not be read) every served one.
// A served one is ready only while the snapshot reads its profile's route ready on the hold the
// endpoint serves now: the one it was started on, or the one a recovery published.
func (r *endpointRegistry) view(stored []control.ProxyEndpoint, storeCode string, snapshot Snapshot) EndpointView {
	out := EndpointView{ObservedAt: snapshot.ObservedAt, Items: []EndpointStatus{}, ErrorCode: storeCode}

	routes := map[string]ProfileRoute{}
	for _, route := range snapshot.Routes {
		routes[route.ProfileID] = route
	}

	read := snapshot.ObservedAt != nil && snapshot.errorCode() == ""

	served := func(item *EndpointStatus, s *servedEndpoint) {
		if !s.serving {
			item.State = EndpointStarting
			return
		}

		started := s.startedAt
		item.ReservationID, item.StartedAt, item.ListenerID = r.reservationOfLocked(s, item.EndpointID), &started, s.listenerID

		if s.metrics != nil {
			metrics := s.metrics()
			item.Metrics = &metrics
		}

		route, ok := routes[item.ProfileID]
		p := r.profiles[item.ProfileID]

		switch {
		case s.stopping:
			item.State = EndpointStopping
		case p != nil && p.recovering:
			item.State = EndpointRecovering
		case !read || (ok && route.State == RouteUnknown):
			item.State = EndpointListening
		case ok && route.State == RouteReady && route.ReservationID == item.ReservationID:
			item.State = EndpointReady
		default:
			item.State = EndpointDegraded
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	known := map[string]bool{}

	for _, endpoint := range stored {
		known[endpoint.ID] = true
		item := endpointItem(endpoint)

		if s, ok := r.served[endpoint.ID]; ok {
			served(&item, s)
		} else if r.faults[endpoint.ID] != "" {
			item.State, item.ErrorCode = EndpointFaulted, r.faults[endpoint.ID]
		}

		out.Items = append(out.Items, item)
	}

	for id, s := range r.served {
		if known[id] {
			continue
		}

		item := endpointItem(s.endpoint)
		served(&item, s)

		// Deleted after it was claimed: its CONNECTs are refused, but its port stays bound until stopped.
		if storeCode == "" {
			item.ErrorCode = CodeEndpointNotFound
			if s.serving && !s.stopping {
				item.State = EndpointDegraded
			}
		}

		out.Items = append(out.Items, item)
	}

	slices.SortFunc(out.Items, func(a, b EndpointStatus) int { return strings.Compare(a.Name, b.Name) })

	return out
}

func storedEndpoints(dataDir string) ([]control.ProxyEndpoint, error) {
	store, err := control.NewStore(filepath.Join(dataDir, "state.json"))
	if err != nil {
		return nil, err
	}

	return store.Endpoints(), nil
}

func (e *labEngine) admitEndpoint(endpointID string) (string, error) {
	endpoint, err := labops.LookupEndpoint(e.dataDir, endpointID)
	if errors.Is(err, control.ErrNotFound) {
		return "", labruntime.Errorf(CodeEndpointNotFound, "endpoint not found")
	}

	if err != nil {
		return "", err
	}

	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		return "", err
	}

	binding, ok := state.Binding(endpoint.ProfileID)
	if !ok {
		return "", labruntime.Errorf(CodeProfileNotBound, "the endpoint's profile has no runtime binding")
	}

	if e.endpoints.recovering(endpoint.ProfileID) {
		return "", labruntime.Errorf(CodeProfileRecovering, "the profile's route is being recovered")
	}

	return binding.RuntimeID, nil
}

// StartEndpoint binds a stored endpoint's port on the hold its profile's route has now, once the
// helper that prepared that hold holds its lease, and serves it until StopEndpoint or a restart.
func (e *labEngine) StartEndpoint(ctx context.Context, endpointID string, step Step) error {
	if err := step("check_endpoint", false); err != nil {
		return err
	}

	endpoint, err := labops.LookupEndpoint(e.dataDir, endpointID)
	if errors.Is(err, control.ErrNotFound) {
		return labruntime.Errorf(CodeEndpointNotFound, "endpoint not found")
	}

	if err != nil {
		return err
	}

	if e.endpoints.recovering(endpoint.ProfileID) {
		return labruntime.Errorf(CodeProfileRecovering, "the profile's route is being recovered")
	}

	if err := e.endpoints.claim(endpoint); err != nil {
		return err
	}

	// Recorded before the port is bound: a controller that ends without stopping it leaves it here.
	if record := e.endpoints.record; record != nil {
		if err := record.add(endpointID); err != nil {
			e.endpoints.unclaim(endpointID)
			return labruntime.Errorf(CodeOperationStore, "the served endpoint could not be recorded")
		}
	}

	listener, err := e.listen(ctx, endpointID, step)
	if err != nil {
		e.endpoints.unclaim(endpointID)

		if record := e.endpoints.record; record != nil {
			if err := record.remove(endpointID); err != nil {
				log.Printf("endpoint %s: failed start not recorded: %v", endpointID, err)
			}
		}

		return err
	}

	e.endpoints.serve(endpointID, listener, e.deps.Now().UTC())

	return step("listening", false)
}

// listenEndpoint binds the endpoint on the hold its profile's route has now. Its profile's policy
// decides whether a supervisor replaces that route after a fault, as serve-endpoint -recover does;
// without one the endpoint stays pinned to this hold and generation.
func (e *labEngine) listenEndpoint(ctx context.Context, endpointID string, step Step) (endpointListener, error) {
	session := &labops.Session{Deps: e.deps, DataDir: e.dataDir, Ctx: ctx}

	authority, keys, err := session.OpenReservationAuthority()
	if err != nil {
		return nil, err
	}

	plan, err := labops.ReadEndpointPlan(e.dataDir, endpointID, authority)
	if err != nil {
		return nil, labops.ReservationError(err)
	}

	provider, err := e.runtimeFor(control.TrustedRuntime{ID: plan.RuntimeID, Provider: plan.Provider, Target: plan.Target})
	if err != nil {
		return nil, err
	}

	session.Provider = provider

	policy := labops.DefaultRecoveryPolicy()

	if e.policies != nil {
		if policy, err = e.policies.policy(plan.ProfileID); err != nil {
			return nil, err
		}
	}

	// Each helper read has its own bound; a busy lease is read again for up to the lease busy wait.
	if err := session.RequirePreparingHelper(ctx, plan.Owner, plan.PublicKeySHA256); err != nil {
		return nil, err
	}

	// With a supervisor, a faulted lab passes: its first reading replaces the route.
	if err := session.RequirePreparedLease(plan.ProfileID, plan.Namespace, plan.ReservationID, authority.Info().ID,
		policy.Enabled); err != nil {
		return nil, err
	}

	live, err := session.EndpointLive(endpointID, plan, authority)
	if err != nil {
		return nil, err
	}

	if err := step("listen", false); err != nil {
		return nil, err
	}

	p, first, err := e.endpoints.join(live)
	if err != nil {
		return nil, err
	}

	// One supervisor per profile, started with its first endpoint, against the lab CLI's too.
	var supervisor *os.File

	if first && policy.Enabled {
		if supervisor, err = e.lockRecovery(plan.ProfileID); err != nil {
			e.endpoints.leave(plan.ProfileID, endpointID)
			return nil, err
		}
	}

	var serving io.Closer

	credentials := func() (control.EndpointCredentials, error) {
		served, lock, err := control.ServedEndpointCredentials(e.dataDir, keys, endpointID)
		serving = lock

		return served, err
	}

	session.Ctx = nil

	listener, err := session.ListenProxy(plan.Port, plan.Protocol, credentials, authority, keys,
		func() *labops.ProxyRoute { return p.routes.Route(endpointID) })
	if err != nil {
		if serving != nil {
			_ = serving.Close()
		}

		if supervisor != nil {
			_ = supervisor.Close()
		}

		e.endpoints.leave(plan.ProfileID, endpointID)

		return nil, endpointCredentialsError(err)
	}

	if supervisor != nil {
		watching := &labops.Session{Deps: e.deps, DataDir: e.dataDir, Provider: provider}
		e.startSupervisor(p, policy, e.runtimeSupervision(p, watching, authority, policy), supervisor)
	}

	return &servingListener{ProxyListener: listener, serving: serving}, nil
}

func (e *labEngine) lockRecovery(profileID string) (*os.File, error) {
	if e.deps.ReservationRoot == nil {
		return nil, labops.ReservationError(control.ErrReservationUnavailable)
	}

	root, err := e.deps.ReservationRoot()
	if err != nil {
		return nil, labops.ReservationError(errors.Join(control.ErrReservationUnavailable, err))
	}

	lock, err := control.LockProfileRecovery(root, profileID)
	if errors.Is(err, control.ErrProfileSupervised) {
		return nil, labruntime.Errorf(labops.CodeProfileSupervised, "another process recovers this profile's route")
	}

	return lock, err
}

// servingListener keeps the endpoint's serving lock until its listener ends: no process rotates the
// credentials it checks, or serves the endpoint twice.
type servingListener struct {
	*labops.ProxyListener
	serving io.Closer
	once    sync.Once
}

func (l *servingListener) Serve(ctx context.Context, clientError func(error)) error {
	defer l.release()

	return l.ProxyListener.Serve(ctx, clientError)
}

func (l *servingListener) Close() error {
	defer l.release()

	return l.ProxyListener.Close()
}

func (l *servingListener) release() { l.once.Do(func() { _ = l.serving.Close() }) }

func endpointCredentialsError(err error) error {
	switch {
	case errors.Is(err, control.ErrEndpointServed):
		return labruntime.Errorf(CodeEndpointActive, "another process serves the endpoint")
	case errors.Is(err, control.ErrEndpointCredentialsBusy):
		return labruntime.Errorf(CodeCredentialsBusy, "the endpoint credentials are locked by another process")
	}

	return err
}

// RotateCredentials replaces a stopped endpoint's credentials. No start of this controller runs
// meanwhile, as both are operations; another process's listener holds the serving lock, and the
// rotation is refused before anything is written.
func (e *labEngine) RotateCredentials(ctx context.Context, endpointID string, step Step) error {
	if err := step("check_endpoint", false); err != nil {
		return err
	}

	if e.endpoints.active(endpointID) {
		return labruntime.Errorf(CodeEndpointActive, "the endpoint is starting or served; stop it first")
	}

	if e.deps.OpenKeys == nil {
		return labruntime.Errorf(CodeKeysUnavailable, "the controller key could not be opened")
	}

	keys, err := e.deps.OpenKeys(e.dataDir)
	if err != nil {
		return labruntime.Errorf(CodeKeysUnavailable, "the controller key could not be opened")
	}

	if _, err := keys.PublicKey(); err != nil {
		return labruntime.Errorf(CodeKeysUnavailable, "the controller key could not be read")
	}

	if err := step("rotate_credentials", true); err != nil {
		return err
	}

	_, err = control.RotateEndpointCredentials(e.dataDir, keys, endpointID)
	if errors.Is(err, control.ErrNotFound) {
		return labruntime.Errorf(CodeEndpointNotFound, "endpoint not found")
	}

	return endpointCredentialsError(err)
}

// SignalStop does at once, before the operation waits for the gate, what a stop needs no gate for:
// its endpoints refuse new clients and their clients end. A profile's last listener to leave cancels
// its recovery, which may hold the gate meanwhile.
func (e *labEngine) SignalStop(op Operation) {
	switch op.Kind {
	case OpStopProxy:
		e.endpoints.signalStop([]string{op.EndpointID})
	case OpStopProfile:
		e.endpoints.signalStop(e.endpoints.servedFor(op.ProfileID))
	}
}

// StopEndpoint closes a served listener and ends its clients; a stopped one has nothing to do.
func (e *labEngine) StopEndpoint(ctx context.Context, endpointID string, step Step) error {
	if err := step("stop_listener", true); err != nil {
		return err
	}

	profileID := e.endpoints.profileOf(endpointID)

	if err := e.endpoints.stopAll([]string{endpointID}, e.stopWait); err != nil {
		return err
	}

	// The last endpoint of a supervised profile ends its supervisor, whichever left last; it gives up
	// the gate it waits for. A stop signalled before the gate may find the listener already gone.
	if profileID != "" {
		if err := e.awaitEndedSupervisors(profileID); err != nil {
			return err
		}
	}

	return step("stopped", false)
}

func newListenerID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])

	return "lst_" + hex.EncodeToString(raw[:])
}

// runtimeOfLocked is the runtime the endpoint's route was planned on; the caller holds r.mu.
func (r *endpointRegistry) runtimeOfLocked(profileID, endpointID string) string {
	if p := r.profiles[profileID]; p != nil {
		if live := p.lives[endpointID]; live != nil {
			return live.Plan.RuntimeID
		}
	}

	return ""
}

// reservationOfLocked is the hold of the endpoint's last route, the faulted one while its profile
// recovers: never the hold it started on once a recovery replaced that. The caller holds r.mu.
func (r *endpointRegistry) reservationOfLocked(s *servedEndpoint, endpointID string) string {
	if p := r.profiles[s.endpoint.ProfileID]; p != nil {
		if live := p.lives[endpointID]; live != nil {
			return live.Plan.ReservationID
		}
	}

	return s.reservationID
}

// readings is the collector's source: every served listener's counters, read from memory under the
// registry's lock, and the time they were read.
func (r *endpointRegistry) readings(now func() time.Time) (time.Time, []telemetry.Reading) {
	r.mu.Lock()
	defer r.mu.Unlock()

	at := now().UTC()
	out := []telemetry.Reading{}

	for id, s := range r.served {
		if !s.serving || s.metrics == nil {
			continue
		}

		m := s.metrics()
		out = append(out, telemetry.Reading{ListenerID: s.listenerID, EndpointID: id, ProfileID: s.endpoint.ProfileID,
			RuntimeID: s.runtimeID, Protocol: s.endpoint.Protocol,
			Counters: telemetry.Counters{ActiveConnections: m.ActiveConnections, Accepted: m.Accepted, Failures: m.Failures,
				BytesSent: m.BytesSent, BytesReceived: m.BytesReceived}})
	}

	return at, out
}
