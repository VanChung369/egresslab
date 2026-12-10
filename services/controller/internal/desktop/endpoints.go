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
	CodeEndpointNotFound    = "ENDPOINT_NOT_FOUND"
	CodeEndpointFailed      = "ENDPOINT_FAILED"
	CodeStateUnavailable    = "STATE_UNAVAILABLE"
	CodeKeysUnavailable     = "KEYS_UNAVAILABLE"
	CodeCredentialsBusy     = "CREDENTIALS_BUSY"
	CodeCredentialsDisabled = "ENDPOINT_AUTHENTICATION_DISABLED"
)

// EndpointStatus never carries credentials.
type EndpointStatus struct {
	EndpointID       string     `json:"endpoint_id"`
	Name             string     `json:"name"`
	ProfileID        string     `json:"profile_id"`
	Protocol         string     `json:"protocol"`
	ListenHost       string     `json:"listen_host"`
	NoAuthentication bool       `json:"no_authentication,omitempty"`
	Port             int        `json:"port"`
	State            string     `json:"state"`
	ListenerID       string     `json:"listener_id,omitempty"` // one per start: a restarted endpoint's counters start again
	ReservationID    string     `json:"reservation_id,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	ErrorCode        string     `json:"error_code,omitempty"`

	Metrics *labops.ProxyMetricsView `json:"metrics,omitempty"`
}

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

// endpointRegistry has its own lock: no CONNECT or status read waits for the operation gate.
type endpointRegistry struct {
	mu               sync.Mutex
	served           map[string]*servedEndpoint
	faults           map[string]string
	left             map[string]string // the profile of each endpoint whose listener ended; served is read first
	profiles         map[string]*profileServe
	editingEndpoints map[string]struct{}
	editingProfiles  map[string]struct{}
	closed           bool

	// Every running supervisor, including one whose profile's last endpoint already ended.
	supervisors map[*profileSupervisor]struct{}

	record *servedRecord // nil: what is served is not recorded
	events *eventLog     // nil: nothing is recorded
}

func newEndpointRegistry() *endpointRegistry {
	return &endpointRegistry{served: map[string]*servedEndpoint{}, faults: map[string]string{}, left: map[string]string{},
		profiles: map[string]*profileServe{}, supervisors: map[*profileSupervisor]struct{}{}}
}

// reportLost marks what an earlier controller left served as lost.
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

// claim marks the endpoint starting, so nothing deletes it or starts it twice meanwhile.
func (r *endpointRegistry) claim(endpoint control.ProxyEndpoint) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	_, endpointEdit := r.editingEndpoints[endpoint.ID]
	_, profileEdit := r.editingProfiles[endpoint.ProfileID]
	if _, served := r.served[endpoint.ID]; served || endpointEdit || profileEdit || r.closed {
		return labruntime.Errorf(CodeEndpointActive, "the endpoint is already served")
	}

	r.served[endpoint.ID] = &servedEndpoint{endpoint: endpoint, done: make(chan struct{})}
	delete(r.faults, endpoint.ID)

	return nil
}

// whileIdle runs fn only while endpointID is idle; no start can claim it until fn returns.
func (r *endpointRegistry) whileIdle(endpointID string, fn func()) bool {
	r.mu.Lock()
	_, editing := r.editingEndpoints[endpointID]
	if _, served := r.served[endpointID]; served || editing {
		r.mu.Unlock()
		return false
	}
	if r.editingEndpoints == nil {
		r.editingEndpoints = make(map[string]struct{})
	}
	r.editingEndpoints[endpointID] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.editingEndpoints, endpointID)
		r.mu.Unlock()
	}()

	fn()

	return true
}

func (r *endpointRegistry) forgetEndpoint(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.left, id)
	delete(r.faults, id)
}

func (r *endpointRegistry) unclaim(endpointID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if s, ok := r.served[endpointID]; ok && !s.serving {
		delete(r.served, endpointID)
		close(s.done)
	}
}

func (r *endpointRegistry) serve(endpointID string, listener endpointListener, now time.Time) {
	ctx, stop := context.WithCancel(context.Background())

	r.mu.Lock()
	s := r.served[endpointID]
	s.reservationID, s.startedAt, s.serving, s.stop = listener.ReservationID(), now, true, stop
	if r.closed {
		stop()
	}
	s.listenerID, s.runtimeID = newListenerID(), r.runtimeOfLocked(s.endpoint.ProfileID, endpointID)

	if measured, ok := listener.(measuredListener); ok {
		s.metrics = measured.Metrics
	}

	r.events.emit(LevelInfo, EventEndpointStarted, Event{EndpointID: endpointID, ProfileID: s.endpoint.ProfileID,
		RuntimeID: s.runtimeID, ReservationID: s.reservationID})
	r.mu.Unlock()

	go func() {
		defer close(s.done)

		err := listener.Serve(ctx, func(err error) {
			log.Printf("endpoint %s client: %s", endpointID, labruntime.ErrorCode(err))
		})

		// Still claimed until its route and record are gone, so a new start never meets either.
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

func (r *endpointRegistry) signalStop(ids []string) (stopping, starting []*servedEndpoint) {

	r.mu.Lock()
	for _, id := range ids {
		s, ok := r.served[id]

		switch {
		case !ok:
		case !s.serving:
			starting = append(starting, s)
		default:
			s.stopping = true
			stopping = append(stopping, s)
		}
	}
	for _, s := range stopping {
		p := r.profiles[s.endpoint.ProfileID]
		if p == nil || p.approval == nil || p.supervisor == nil {
			continue
		}
		alive := false
		for id := range p.lives {
			if !r.endpointStoppingLocked(id) {
				alive = true
				break
			}
		}
		if !alive {
			p.supervisor.stop()
			p.supervisor = nil
		}
	}
	r.mu.Unlock()

	for _, s := range stopping {
		s.stop()
	}

	return stopping, starting
}

// stopAll stops every listener at once and waits for them together, so a slow one never keeps the
// others serving.
func (r *endpointRegistry) stopAll(ids []string, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	return r.stopAllContext(ctx, ids, false)
}

func (r *endpointRegistry) shutdown(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	ids := make([]string, 0, len(r.served))
	for id := range r.served {
		ids = append(ids, id)
	}
	for supervisor := range r.supervisors {
		supervisor.stop()
	}
	r.mu.Unlock()
	return errors.Join(r.stopAllContext(ctx, ids, true), r.endSupervisors(ctx))
}

// endSupervisors cancels every supervisor, one that started meanwhile included, and waits for them.
func (r *endpointRegistry) endSupervisors(ctx context.Context) error {
	for {
		var next *profileSupervisor

		r.mu.Lock()
		for supervisor := range r.supervisors {
			supervisor.stop()
			next = supervisor
		}
		r.mu.Unlock()

		if next == nil {
			return nil
		}

		select {
		case <-next.done:
			continue
		default:
		}

		select {
		case <-next.done:
		case <-ctx.Done():
			return labruntime.Errorf(labruntime.CodeStateUncertain, "a recovery did not end in time")
		}
	}
}

func (r *endpointRegistry) stopAllContext(ctx context.Context, ids []string, shuttingDown bool) error {
	stopping, starting := r.signalStop(ids)
	if shuttingDown {
		// The operation context was cancelled. Wait for a start to remove its record or for its
		// listener to finish after serve sees that the registry is closed.
		stopping = append(stopping, starting...)
		starting = nil
	}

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
		ids := make([]string, len(starting))
		for i, s := range starting {
			ids[i] = s.endpoint.ID
		}
		return labruntime.Errorf(CodeEndpointActive, strings.Join(ids, ", ")+" is starting")
	}

	return nil
}

func (r *endpointRegistry) active(endpointID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	_, ok := r.served[endpointID]

	return ok
}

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
		Protocol: endpoint.Protocol, ListenHost: endpoint.ListenHost, NoAuthentication: endpoint.NoAuthentication,
		Port: endpoint.Port, State: EndpointStopped}
}

// view lists every served endpoint even when the store could not be read. A served one is ready only
// while its profile's route is ready on the hold it serves now.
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

	profile, err := labops.LoadProfile(e.dataDir, endpoint.ProfileID)
	if err != nil {
		return "", err
	}

	if err := labops.RequireEndpointProfile(profile); err != nil {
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

// StartEndpoint serves only once the helper that prepared the route's hold holds its lease.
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

	profile, err := labops.LoadProfile(e.dataDir, endpoint.ProfileID)
	if err != nil {
		return err
	}
	if err := labops.RequireEndpointProfile(profile); err != nil {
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
		if record := e.endpoints.record; record != nil {
			if err := record.remove(endpointID); err != nil {
				log.Printf("endpoint %s: failed start not recorded: %v", endpointID, err)
			}
		}
		e.endpoints.unclaim(endpointID)

		return err
	}

	e.endpoints.serve(endpointID, listener, e.deps.Now().UTC())

	return step("listening", false)
}

// listenEndpoint: without a recovery policy the endpoint stays pinned to this hold and generation.
func (e *labEngine) listenEndpoint(ctx context.Context, endpointID string, step Step) (endpointListener, error) {
	session := &labops.Session{Deps: e.deps, DataDir: e.dataDir, Ctx: ctx}

	authority, keys, err := session.OpenReservationAuthority()
	if err != nil {
		return nil, err
	}

	plan, err := labops.ReadDesktopEndpointPlan(e.dataDir, endpointID, authority)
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

	// One supervisor per profile, started with its first endpoint, against the lab CLI's too.
	var supervisor *os.File
	supervising := false
	defer func() {
		if supervisor != nil && !supervising {
			_ = supervisor.Close()
		}
	}()

	var routeApproval *labops.RouteRecoveryApproval
	if plan.DoubleHop && policy.Enabled {
		// A rebuild holds the recovery lock through its binding lock: refused now, not after the binding wait.
		if !e.endpoints.hasSupervisor(plan.ProfileID) {
			if supervisor, err = e.lockRecovery(plan.ProfileID); err != nil {
				return nil, err
			}
		}
		approval, err := session.CaptureRouteRecoveryApproval(ctx, plan, authority, policy)
		if err != nil {
			return nil, err
		}
		routeApproval = &approval
	} else if err := session.RequireEndpointTraffic(ctx, plan, authority, policy.Enabled); err != nil {
		return nil, err
	}

	live, err := session.EndpointLive(endpointID, plan, authority)
	if err != nil {
		return nil, err
	}

	if err := step("listen", false); err != nil {
		return nil, err
	}

	p, first, err := e.endpoints.join(live, routeApproval)
	if err != nil {
		return nil, err
	}

	if first && policy.Enabled && supervisor == nil {
		if supervisor, err = e.lockRecovery(plan.ProfileID); err != nil {
			e.endpoints.leave(plan.ProfileID, endpointID)
			return nil, err
		}
	}

	var serving io.Closer

	credentials := func() (control.EndpointCredentials, error) {
		served, lock, err := control.ServedEndpointCredentialsForPort(e.dataDir, keys, endpointID, plan.Port)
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

		e.endpoints.leave(plan.ProfileID, endpointID)

		return nil, endpointCredentialsError(err)
	}

	if first && supervisor != nil {
		supervising = true
		watching := &labops.Session{Deps: e.deps, DataDir: e.dataDir, Provider: provider}
		e.startSupervisor(p, policy, e.runtimeSupervision(p, watching, authority, policy, routeApproval), supervisor)
	}

	return &servingListener{ProxyListener: listener, serving: serving, endpointID: endpointID}, nil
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
	serving    io.Closer
	endpointID string
	once       sync.Once
}

func (l *servingListener) Serve(ctx context.Context, clientError func(error)) error {
	defer l.release()

	err := l.ProxyListener.Serve(ctx, clientError)
	lingerAfterClients(l.endpointID)

	return err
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
	case errors.Is(err, control.ErrEndpointAuthenticationDisabled):
		return labruntime.Errorf(CodeCredentialsDisabled, err.Error())
	case errors.Is(err, control.ErrEndpointPortChanged):
		return labruntime.Errorf(labruntime.CodeInvalidRequest, err.Error())
	case errors.Is(err, control.ErrEndpointNonceUnsynced):
		return labruntime.Errorf(labruntime.CodeStateUncertain, "credentials changed but durability is unconfirmed; read them again")
	}

	return err
}

// RotateCredentials is refused before anything is written while another process holds the serving
// lock; this controller's starts cannot run meanwhile, as both are operations.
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

func (r *endpointRegistry) runtimeOfLocked(profileID, endpointID string) string {
	if p := r.profiles[profileID]; p != nil {
		if live := p.lives[endpointID]; live != nil {
			return live.Plan.RuntimeID
		}
	}

	return ""
}

// reservationOfLocked is the hold of the endpoint's last route, never the one it started on once a
// recovery replaced that.
func (r *endpointRegistry) reservationOfLocked(s *servedEndpoint, endpointID string) string {
	if p := r.profiles[s.endpoint.ProfileID]; p != nil {
		if live := p.lives[endpointID]; live != nil {
			return live.Plan.ReservationID
		}
	}

	return s.reservationID
}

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
