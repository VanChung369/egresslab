package desktop

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	EndpointStopped   = "stopped"
	EndpointStarting  = "starting"
	EndpointListening = "listening" // served, but the route could not be read
	EndpointReady     = "ready"
	EndpointDegraded  = "degraded" // served, but the route is not ready on the hold it was started on
	EndpointFaulted   = "faulted"  // the listener ended on its own
)

const (
	CodeEndpointNotFound = "ENDPOINT_NOT_FOUND"
	CodeEndpointFailed   = "ENDPOINT_FAILED"
	CodeStateUnavailable = "STATE_UNAVAILABLE"
	CodeKeysUnavailable  = "KEYS_UNAVAILABLE"
)

// EndpointStatus is one stored endpoint as the app serves it: never its credentials.
type EndpointStatus struct {
	EndpointID    string     `json:"endpoint_id"`
	Name          string     `json:"name"`
	ProfileID     string     `json:"profile_id"`
	Protocol      string     `json:"protocol"`
	Port          int        `json:"port"`
	State         string     `json:"state"`
	ReservationID string     `json:"reservation_id,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	ErrorCode     string     `json:"error_code,omitempty"`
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

// servedEndpoint keeps what the endpoint was when it was claimed, so it can still be shown and
// stopped once it is no longer stored or the store cannot be read.
type servedEndpoint struct {
	endpoint      control.ProxyEndpoint
	reservationID string
	startedAt     time.Time
	serving       bool
	stop          context.CancelFunc
	done          chan struct{}
}

// endpointRegistry holds the listeners this controller serves. It has its own lock: no CONNECT and
// no status read waits for the operation gate.
type endpointRegistry struct {
	mu     sync.Mutex
	served map[string]*servedEndpoint
	faults map[string]string
}

func newEndpointRegistry() *endpointRegistry {
	return &endpointRegistry{served: map[string]*servedEndpoint{}, faults: map[string]string{}}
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
	r.mu.Unlock()

	go func() {
		defer close(done)

		err := listener.Serve(ctx, func(err error) {
			log.Printf("endpoint %s client: %s", endpointID, labruntime.ErrorCode(err))
		})

		r.mu.Lock()
		delete(r.served, endpointID)
		if err != nil && ctx.Err() == nil {
			r.faults[endpointID] = CodeEndpointFailed
			log.Printf("endpoint %s stopped: %s", endpointID, labruntime.ErrorCode(err))
		}
		r.mu.Unlock()

		stop()
	}()
}

// stop ends a served listener and waits up to wait for its clients; false if nothing was served.
func (r *endpointRegistry) stop(endpointID string, wait time.Duration) (bool, error) {
	r.mu.Lock()
	s, ok := r.served[endpointID]
	if ok && !s.serving {
		r.mu.Unlock()
		return true, labruntime.Errorf(CodeEndpointActive, "the endpoint is starting")
	}
	r.mu.Unlock()

	if !ok {
		return false, nil
	}

	s.stop()

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case <-s.done:
		return true, nil
	case <-timer.C:
		return true, labruntime.Errorf(labruntime.CodeStateUncertain, "the endpoint's clients did not end in time")
	}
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
		Protocol: endpoint.Protocol, Port: endpoint.Port, State: EndpointStopped}
}

// view lists every stored endpoint, or with storeCode (the store could not be read) every served one.
// A served one is ready only while the snapshot reads its profile's route ready on the hold it was
// started on.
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
		item.ReservationID, item.StartedAt = s.reservationID, &started

		route, ok := routes[item.ProfileID]

		switch {
		case !read || (ok && route.State == RouteUnknown):
			item.State = EndpointListening
		case ok && route.State == RouteReady && route.ReservationID == s.reservationID:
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
			if s.serving {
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

	if err := e.endpoints.claim(endpoint); err != nil {
		return err
	}

	listener, err := e.listen(ctx, endpointID, step)
	if err != nil {
		e.endpoints.unclaim(endpointID)
		return err
	}

	e.endpoints.serve(endpointID, listener, e.deps.Now().UTC())

	return step("listening", false)
}

// listenEndpoint is serve-endpoint without -recover, pinned to the hold and generation found now.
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

	// Each helper read has its own bound; a busy lease is read again for up to the lease busy wait.
	if err := session.RequirePreparingHelper(ctx, plan.Owner, plan.PublicKeySHA256); err != nil {
		return nil, err
	}

	if err := session.RequirePreparedLease(plan.ProfileID, plan.Namespace, plan.ReservationID, authority.Info().ID, false); err != nil {
		return nil, err
	}

	live, err := session.EndpointLive(endpointID, plan, authority)
	if err != nil {
		return nil, err
	}

	if err := step("listen", false); err != nil {
		return nil, err
	}

	credentials := func() (control.EndpointCredentials, error) {
		return control.LoadEndpointCredentials(e.dataDir, keys, endpointID)
	}

	session.Ctx = nil

	return session.ListenProxy(plan.Port, plan.Protocol, credentials, authority, keys, func() *labops.ProxyRoute { return &live.Route })
}

// StopEndpoint closes a served listener and ends its clients; a stopped one has nothing to do.
func (e *labEngine) StopEndpoint(ctx context.Context, endpointID string, step Step) error {
	if err := step("stop_listener", true); err != nil {
		return err
	}

	if _, err := e.endpoints.stop(endpointID, e.stopWait); err != nil {
		return err
	}

	return step("stopped", false)
}
