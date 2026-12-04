package desktop

import (
	"context"
	"errors"
	"io"
	"log"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	CodeProfileRecovering = "PROFILE_RECOVERING"
	CodeRecoveryExhausted = "RECOVERY_EXHAUSTED"
	CodeRecoveryStopped   = "RECOVERY_STOPPED"
	CodeRouteLost         = "ROUTE_LOST"

	gatePoll  = 20 * time.Millisecond
	drainPoll = 100 * time.Millisecond
)

type routeSet struct {
	routes map[string]*labops.EndpointLive
}

// profileRoutes is what a profile's listeners serve: each endpoint's route on the profile's one hold,
// published as a whole and never changed once published. Nil while the route is suspended: every
// listener of the profile then refuses new clients.
type profileRoutes struct{ current atomic.Pointer[routeSet] }

func (p *profileRoutes) Suspend() { p.current.Store(nil) }

func (p *profileRoutes) Route(endpointID string) *labops.ProxyRoute {
	set := p.current.Load()
	if set == nil {
		return nil
	}

	live, ok := set.routes[endpointID]
	if !ok {
		return nil
	}

	return &live.Route
}

// Publish copies routes: a later change of the caller's map never reaches a listener.
func (p *profileRoutes) Publish(routes map[string]*labops.EndpointLive) {
	p.current.Store(&routeSet{routes: maps.Clone(routes)})
}

// profileServe is one profile's served endpoints. Its fields belong to the registry, under its lock.
type profileServe struct {
	profileID  string
	routes     profileRoutes
	lives      map[string]*labops.EndpointLive // each served endpoint's last route, faulted ones included
	recovering bool
	supervisor *profileSupervisor // nil without automatic recovery
}

type profileSupervisor struct {
	profileID string
	stop      context.CancelFunc
	done      chan struct{}
	lock      io.Closer
	once      sync.Once
}

// release gives up the profile's recovery lock, once.
func (s *profileSupervisor) release() { s.once.Do(func() { _ = s.lock.Close() }) }

// join adds an endpoint's route to its profile's set and publishes it before its listener binds. All
// of a profile's endpoints serve its one hold, and none joins while the profile recovers.
func (r *endpointRegistry) join(live *labops.EndpointLive) (*profileServe, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	profileID := live.Plan.ProfileID

	p := r.profiles[profileID]
	if p == nil {
		p = &profileServe{profileID: profileID, lives: map[string]*labops.EndpointLive{}}
		r.profiles[profileID] = p
	}

	if p.recovering {
		return nil, false, labruntime.Errorf(CodeProfileRecovering, "the profile's route is being recovered")
	}

	for _, other := range p.lives {
		if other.Plan.ReservationID != live.Plan.ReservationID {
			return nil, false, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
				"the profile's other endpoints serve another hold; stop them first")
		}
	}

	p.lives[live.Plan.EndpointID] = live
	p.routes.Publish(p.lives)

	return p, len(p.lives) == 1 && p.supervisor == nil, nil
}

// leave removes an endpoint that no longer listens; the last one ends its profile's supervisor.
func (r *endpointRegistry) leave(profileID, endpointID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	p := r.profiles[profileID]
	if p == nil {
		return
	}

	delete(p.lives, endpointID)

	if !p.recovering {
		p.routes.Publish(p.lives)
	}

	if len(p.lives) == 0 {
		if p.supervisor != nil {
			p.supervisor.stop()
		}

		delete(r.profiles, profileID)
	}
}

// whileProfileIdle runs fn only while no endpoint of profileID is starting or served, and no start
// can claim one until fn returns.
func (r *endpointRegistry) whileProfileIdle(profileID string, fn func()) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, s := range r.served {
		if s.endpoint.ProfileID == profileID {
			return false
		}
	}

	fn()

	return true
}

// supervised sets p's supervisor, once its listener is bound; it is known until its goroutine ends.
func (r *endpointRegistry) supervised(p *profileServe, supervisor *profileSupervisor) {
	r.mu.Lock()
	defer r.mu.Unlock()

	p.supervisor = supervisor
	r.supervisors[supervisor] = struct{}{}
}

func (r *endpointRegistry) unsupervised(supervisor *profileSupervisor) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.supervisors, supervisor)
}

// endingSupervisors are the supervisors of profileID still running after its last endpoint left.
func (r *endpointRegistry) endingSupervisors(profileID string) []*profileSupervisor {
	r.mu.Lock()
	defer r.mu.Unlock()

	ending := []*profileSupervisor{}

	for supervisor := range r.supervisors {
		if supervisor.profileID != profileID {
			continue
		}

		if p := r.profiles[profileID]; p == nil || p.supervisor != supervisor {
			ending = append(ending, supervisor)
		}
	}

	return ending
}

func (r *endpointRegistry) profileOf(endpointID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if s, ok := r.served[endpointID]; ok {
		return s.endpoint.ProfileID
	}

	return r.left[endpointID]
}

func (r *endpointRegistry) supervisorFor(p *profileServe) *profileSupervisor {
	r.mu.Lock()
	defer r.mu.Unlock()

	return p.supervisor
}

func (r *endpointRegistry) lives(p *profileServe) map[string]*labops.EndpointLive {
	r.mu.Lock()
	defer r.mu.Unlock()

	return maps.Clone(p.lives)
}

// suspend refuses every new client of the profile until a recovery publishes its new routes.
func (r *endpointRegistry) suspend(p *profileServe) map[string]*labops.EndpointLive {
	r.mu.Lock()
	defer r.mu.Unlock()

	p.recovering = true
	p.routes.Suspend()

	// No client joins a suspended route once this returns; the drain ends those that had.
	for _, live := range p.lives {
		if live.Route.Clients != nil {
			live.Route.Clients.Close()
		}
	}

	return maps.Clone(p.lives)
}

// publish serves the recovered routes of the endpoints still served.
func (r *endpointRegistry) publish(p *profileServe, next map[string]*labops.EndpointLive) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for id := range p.lives {
		if live, ok := next[id]; ok {
			p.lives[id] = live
		}
	}

	p.recovering = false
	p.routes.Publish(p.lives)
}

func (r *endpointRegistry) recovering(profileID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	p := r.profiles[profileID]

	return p != nil && p.recovering
}

// endProfile stops every listener of the profile, each reported with code; false if any outlasted
// its wait.
func (r *endpointRegistry) endProfile(p *profileServe, code string, wait time.Duration) bool {
	r.mu.Lock()
	ids := []string{}

	for id := range p.lives {
		ids = append(ids, id)
		r.faults[id] = code
	}
	r.mu.Unlock()

	if err := r.stopAll(ids, wait); err != nil {
		log.Printf("profile %s: %v", p.profileID, err)
		return false
	}

	return true
}

// recoveryCode is what the endpoints of a profile whose recovery stopped are reported with.
func recoveryCode(err error) string {
	if errors.Is(err, labops.ErrRecoveryExceeded) {
		return CodeRecoveryExhausted
	}

	if code := labruntime.ErrorCode(err); code != labruntime.CodeInternal {
		return code
	}

	return CodeRecoveryStopped
}

// lockGate takes the operation gate unless ctx ends first: a stop of the last endpoint, holding the
// gate, ends its supervisor and waits for it.
func lockGate(ctx context.Context, gate *sync.Mutex) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		if gate.TryLock() {
			return nil
		}

		timer := time.NewTimer(gatePoll)

		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// endProfile stops every listener of the profile, each reported with code. Its clients are refused
// at once; the stop holds the operation gate, so no endpoint of the profile is midway through its
// start and left serving.
func (e *labEngine) endProfile(ctx context.Context, p *profileServe, code string) {
	e.endpoints.suspend(p)

	if e.gate != nil {
		if err := lockGate(ctx, e.gate); err != nil {
			return
		}
		defer e.gate.Unlock()
	}

	// Once nothing of the profile is served, the next operation the gate admits finds it unlocked.
	if e.endpoints.endProfile(p, code, e.stopWait) {
		if supervisor := e.endpoints.supervisorFor(p); supervisor != nil {
			supervisor.release()
		}
	}
}

// awaitEndedSupervisors waits, bounded, for the supervisors of profileID its last endpoint ended: no
// recovery step of the profile runs once it returns.
func (e *labEngine) awaitEndedSupervisors(profileID string) error {
	timer := time.NewTimer(e.stopWait)
	defer timer.Stop()

	for _, supervisor := range e.endpoints.endingSupervisors(profileID) {
		select {
		case <-supervisor.done:
		case <-timer.C:
			return labruntime.Errorf(labruntime.CodeStateUncertain, "the profile's recovery did not end in time")
		}
	}

	return nil
}

// supervision watches and recovers one profile's route; tests stand in for the runtime.
type supervision struct {
	watch   func(ctx context.Context, plan labops.EndpointPlan) error
	recover func(ctx context.Context, faulted map[string]*labops.EndpointLive, budget *labops.RecoveryBudget) error
}

// startSupervisor makes this controller the only automatic recovery of the profile, as lock is held.
func (e *labEngine) startSupervisor(p *profileServe, policy labops.RecoveryPolicy, run supervision, lock io.Closer) {
	ctx, stop := context.WithCancel(context.Background())
	supervisor := &profileSupervisor{profileID: p.profileID, stop: stop, done: make(chan struct{}), lock: lock}

	e.endpoints.supervised(p, supervisor)

	go func() {
		defer close(supervisor.done)
		defer e.endpoints.unsupervised(supervisor)
		defer supervisor.release()
		defer stop()

		e.supervise(ctx, p, policy, run)
	}()
}

// supervise replaces the profile's route after each fault the helper confirms, as the policy allows,
// until ctx ends or anything it may not recover from stops the profile's endpoints.
func (e *labEngine) supervise(ctx context.Context, p *profileServe, policy labops.RecoveryPolicy, run supervision) {
	budget := labops.NewRecoveryBudget(policy)

	for {
		var plan labops.EndpointPlan

		lives := e.endpoints.lives(p)
		if len(lives) == 0 {
			return
		}

		for _, live := range lives {
			plan = live.Plan
		}

		err := run.watch(ctx, plan)
		if ctx.Err() != nil {
			return
		}

		route := Event{ProfileID: p.profileID, RuntimeID: plan.RuntimeID, ReservationID: plan.ReservationID}

		if !errors.Is(err, labops.ErrRouteFaulted) {
			log.Printf("profile %s: route lost: %v", p.profileID, err)

			route.ErrorCode = CodeRouteLost
			e.endpoints.events.emit(LevelError, EventRouteLost, route)
			e.endProfile(ctx, p, CodeRouteLost)

			return
		}

		// The last endpoint may have left since the reading: nothing is left to recover.
		faulted := e.endpoints.suspend(p)
		if len(faulted) == 0 || ctx.Err() != nil {
			return
		}

		log.Printf("profile %s: route faulted; its endpoints refuse new clients until it is replaced", p.profileID)
		e.endpoints.events.emit(LevelWarning, EventRouteFaulted, route)

		// With no attempt left, nothing is released or deleted: the user decides.
		if budget.Exhausted(time.Now()) {
			route.ErrorCode = CodeRecoveryExhausted
			e.endpoints.events.emit(LevelError, EventRecoveryNoMore, route)
			e.endProfile(ctx, p, CodeRecoveryExhausted)

			return
		}

		e.drain(ctx, faulted)

		if ctx.Err() != nil {
			return
		}

		err = run.recover(ctx, faulted, budget)
		if ctx.Err() != nil {
			return
		}

		if err != nil {
			log.Printf("profile %s: recovery stopped: %v", p.profileID, err)

			route.ErrorCode = recoveryCode(err)
			e.endpoints.events.emit(LevelError, EventRecoveryEnded, route)
			e.endProfile(ctx, p, recoveryCode(err))

			return
		}

		log.Printf("profile %s: route replaced; attempts used %d of %d", p.profileID, budget.Used(time.Now()), budget.Limit())

		replaced := Event{ProfileID: p.profileID, RuntimeID: plan.RuntimeID}
		for _, live := range e.endpoints.lives(p) {
			replaced.ReservationID = live.Plan.ReservationID
		}

		e.endpoints.events.emit(LevelInfo, EventRouteReplaced, replaced)
	}
}

// drain ends the clients of the faulted routes and waits, bounded, for them to go: the helper closed
// their streams, and the hold they were minted on is released next.
func (e *labEngine) drain(ctx context.Context, faulted map[string]*labops.EndpointLive) {
	for _, live := range faulted {
		if live.Route.Clients != nil {
			live.Route.Clients.End()
		}
	}

	deadline := time.Now().Add(e.drainWait)

	for time.Now().Before(deadline) {
		busy := false

		for _, live := range faulted {
			if live.Route.Clients != nil && live.Route.Clients.Count() > 0 {
				busy = true
			}
		}

		if !busy {
			return
		}

		timer := time.NewTimer(drainPoll)

		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// runtimeSupervision is the supervision of a profile served on session's runtime.
func (e *labEngine) runtimeSupervision(p *profileServe, session *labops.Session, authority *control.ReservationAuthority,
	policy labops.RecoveryPolicy) supervision {
	return supervision{
		watch: func(ctx context.Context, plan labops.EndpointPlan) error {
			return session.WatchRoute(ctx, e.recoveryTimings, plan)
		},
		recover: func(ctx context.Context, faulted map[string]*labops.EndpointLive, budget *labops.RecoveryBudget) error {
			return e.recoverProfile(ctx, p, session, authority, policy, budget, faulted)
		},
	}
}

// recoverProfile runs labops' recovery of the profile as a recorded operation: each phase that
// changes the runtime holds the operation gate, never a wait between them, and every endpoint still
// served is re-verified on the new hold before any of them is published.
func (e *labEngine) recoverProfile(ctx context.Context, p *profileServe, session *labops.Session,
	authority *control.ReservationAuthority, policy labops.RecoveryPolicy, budget *labops.RecoveryBudget,
	faulted map[string]*labops.EndpointLive) error {
	op := e.track(OpRecoverProfile, p.profileID)

	var representative *labops.EndpointLive
	for _, live := range faulted {
		representative = live
	}

	recovery := &labops.Recovery{
		Session:   session,
		Timings:   e.recoveryTimings,
		Authority: authority,
		Policy:    policy,
		Budget:    budget,
		Log: func(format string, args ...any) {
			log.Printf("profile %s recovery: "+format, append([]any{p.profileID}, args...)...)
		},
		Exclusive: func(ctx context.Context, phase string, run func() error) error {
			if e.gate != nil {
				if err := lockGate(ctx, e.gate); err != nil {
					return err
				}
				defer e.gate.Unlock()
			}

			// No phase changes the runtime before its intent is on disk.
			if err := op.step(phase, true); err != nil {
				return err
			}

			return run()
		},
		Preflight: func() error {
			for _, live := range e.endpoints.lives(p) {
				if err := labops.RequireServedEndpoint(e.dataDir, live.Plan.EndpointRoute); err != nil {
					return err
				}
			}

			return nil
		},
		Rebuilt: func(ctx context.Context, s *labops.Session, reserved labops.ReserveResult) error {
			next := map[string]*labops.EndpointLive{}

			for id, live := range e.endpoints.lives(p) {
				rebuilt, err := s.RecoveredEndpoint(ctx, authority, reserved, live)
				if err != nil {
					return err
				}

				next[id] = rebuilt
			}

			_ = op.step("publish_routes", false)
			e.endpoints.publish(p, next)

			return nil
		},
	}

	err := recovery.Run(ctx, representative)
	op.finish(ctx, err)

	return err
}
