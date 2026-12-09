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

// profileRoutes is published as a whole and never changed once published. Nil while suspended: every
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

// profileServe's fields belong to the registry, under its lock.
type profileServe struct {
	profileID  string
	routes     profileRoutes
	lives      map[string]*labops.EndpointLive // each served endpoint's last route, faulted ones included
	recovering bool
	supervisor *profileSupervisor // nil without automatic recovery, and once stopped
	approval   *labops.RouteRecoveryApproval
}

type profileSupervisor struct {
	profileID string
	stop      context.CancelFunc
	done      chan struct{}
	lock      io.Closer
	once      sync.Once
}

func (s *profileSupervisor) release() { s.once.Do(func() { _ = s.lock.Close() }) }

// join publishes the route before its listener binds. All of a profile's endpoints serve its one
// hold, and none joins while the profile recovers.
func (r *endpointRegistry) join(live *labops.EndpointLive, approval *labops.RouteRecoveryApproval) (*profileServe, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	profileID := live.Plan.ProfileID

	p := r.profiles[profileID]
	if p == nil {
		p = &profileServe{profileID: profileID, lives: map[string]*labops.EndpointLive{}, approval: approval}
		r.profiles[profileID] = p
	}

	if p.recovering {
		return nil, false, labruntime.Errorf(CodeProfileRecovering, "the profile's route is being recovered")
	}
	if (p.approval == nil) != (approval == nil) || (approval != nil && *p.approval != *approval) {
		return nil, false, labruntime.Errorf(labruntime.CodeOwnershipMismatch, "profile endpoints have different recovery approvals")
	}

	for _, other := range p.lives {
		if other.Plan.ReservationID != live.Plan.ReservationID || other.Plan.Owner != live.Plan.Owner || other.Plan.DoubleHop != live.Plan.DoubleHop {
			return nil, false, labruntime.Errorf(labruntime.CodeOwnershipMismatch,
				"the profile's other endpoints serve another hold; stop them first")
		}
	}

	p.lives[live.Plan.EndpointID] = live
	p.routes.Publish(p.lives)

	return p, p.supervisor == nil, nil
}

func (r *endpointRegistry) hasSupervisor(profileID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	p := r.profiles[profileID]

	return p != nil && p.supervisor != nil
}

// leave: the last endpoint to leave ends its profile's supervisor.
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

// whileProfileIdle runs fn only while no endpoint of profileID is starting or served; no start can
// claim one until fn returns.
func (r *endpointRegistry) whileProfileIdle(profileID string, fn func()) bool {
	r.mu.Lock()
	if _, editing := r.editingProfiles[profileID]; editing {
		r.mu.Unlock()
		return false
	}
	for _, s := range r.served {
		if s.endpoint.ProfileID == profileID {
			r.mu.Unlock()
			return false
		}
	}
	if r.editingProfiles == nil {
		r.editingProfiles = make(map[string]struct{})
	}
	r.editingProfiles[profileID] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.editingProfiles, profileID)
		r.mu.Unlock()
	}()

	fn()

	return true
}

// supervised runs once the listener is bound; the supervisor is known until its goroutine ends.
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

	if p := r.profiles[supervisor.profileID]; p != nil && p.supervisor == supervisor {
		p.supervisor = nil
	}
}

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

func (r *endpointRegistry) endpointStoppingLocked(id string) bool {
	s := r.served[id]
	return s != nil && s.stopping
}

func (r *endpointRegistry) recoveryLives(p *profileServe) map[string]*labops.EndpointLive {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.profiles[p.profileID] != p || !p.recovering {
		return nil
	}
	lives := make(map[string]*labops.EndpointLive, len(p.lives))
	for id, live := range p.lives {
		if !r.endpointStoppingLocked(id) {
			lives[id] = live
		}
	}
	return lives
}

func (r *endpointRegistry) publishDoubleHop(ctx context.Context, p *profileServe, faulted, next map[string]*labops.EndpointLive) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if r.closed || r.profiles[p.profileID] != p || !p.recovering {
		return context.Canceled
	}

	var owner control.LeaseOwner
	var reservationID string
	complete := make(map[string]*labops.EndpointLive, len(p.lives))
	for id, current := range p.lives {
		if r.endpointStoppingLocked(id) {
			continue
		}
		old, replacement := faulted[id], next[id]
		if old == nil || current != old || replacement == nil || !old.Plan.DoubleHop ||
			!labops.SameServedEndpoint(old.Plan.EndpointRoute, replacement.Plan.EndpointRoute) {
			return errors.New("incomplete rebuilt endpoint set")
		}
		plan := replacement.Plan
		if !control.ValidReservationID(plan.ReservationID) || !plan.Owner.Valid() ||
			plan.ReservationID == old.Plan.ReservationID || plan.Namespace == old.Plan.Namespace ||
			plan.Owner.TunnelGeneration == old.Plan.Owner.TunnelGeneration || plan.Owner.HelperEpoch != old.Plan.Owner.HelperEpoch {
			return control.ErrRouteRebuildIdentity
		}
		if reservationID == "" {
			reservationID, owner = plan.ReservationID, plan.Owner
		}
		if plan.ReservationID != reservationID || plan.Owner != owner {
			return errors.New("rebuilt endpoints disagree on ownership")
		}
		complete[id] = replacement
	}
	if len(complete) == 0 {
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.lives = complete
	p.recovering = false
	p.routes.Publish(complete)
	return nil
}

func (r *endpointRegistry) recovering(profileID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	p := r.profiles[profileID]

	return p != nil && p.recovering
}

// endProfile is false if any listener outlasted its wait.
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

// endProfile holds the operation gate, so no endpoint is midway through its start and left serving.
func (e *labEngine) endProfile(ctx context.Context, p *profileServe, code string) {
	e.endpoints.suspend(p)

	if e.gate != nil {
		if err := lockGate(ctx, e.gate); err != nil {
			return
		}
		defer e.gate.Unlock()
	}

	// Once nothing of the profile is served, the next operation the gate admits finds it unlocked. A
	// Double-hop stop clears the supervisor, so it is read first.
	supervisor := e.endpoints.supervisorFor(p)
	if e.endpoints.endProfile(p, code, e.stopWait) && supervisor != nil {
		supervisor.release()
	}
}

// awaitEndedSupervisors waits, bounded: no recovery step of the profile runs once it returns.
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

// supervision lets tests stand in for the runtime.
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

// supervise recovers only faults the helper confirms; anything it may not recover from stops the
// profile's endpoints.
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

// drain waits, bounded, for the faulted routes' clients to go: the helper closed their streams, and
// the hold they were minted on is released next.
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

// undrained refuses a recovery while a client of a faulted route remains after the drain.
func undrained(faulted map[string]*labops.EndpointLive) error {
	for _, old := range faulted {
		if clients := old.Route.Clients; clients != nil && clients.Count() != 0 {
			return errors.New("old generation clients did not drain")
		}
	}

	return nil
}

func (e *labEngine) runtimeSupervision(p *profileServe, session *labops.Session, authority *control.ReservationAuthority,
	policy labops.RecoveryPolicy, approval *labops.RouteRecoveryApproval) supervision {
	return supervision{
		watch: func(ctx context.Context, plan labops.EndpointPlan) error {
			return session.WatchRoute(ctx, e.recoveryTimings, plan)
		},
		recover: func(ctx context.Context, faulted map[string]*labops.EndpointLive, budget *labops.RecoveryBudget) error {
			return e.recoverProfileWithApproval(ctx, p, session, authority, policy, budget, faulted, approval)
		},
	}
}

// recoverProfile holds the operation gate for each phase that changes the runtime, never between
// them, and re-verifies every endpoint still served on the new hold before publishing any.
func (e *labEngine) recoverProfile(ctx context.Context, p *profileServe, session *labops.Session,
	authority *control.ReservationAuthority, policy labops.RecoveryPolicy, budget *labops.RecoveryBudget,
	faulted map[string]*labops.EndpointLive) error {
	return e.recoverProfileWithApproval(ctx, p, session, authority, policy, budget, faulted, nil)
}

func (e *labEngine) recoverProfileWithApproval(ctx context.Context, p *profileServe, session *labops.Session,
	authority *control.ReservationAuthority, policy labops.RecoveryPolicy, budget *labops.RecoveryBudget,
	faulted map[string]*labops.EndpointLive, approval *labops.RouteRecoveryApproval) error {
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

			// Double-hop records the mutating release in RecordAttempt after its read-only checks.
			if err := op.step(phase, approval == nil); err != nil {
				return err
			}

			return run()
		},
		Checkpoint:    op.step,
		RecordAttempt: op.recordAttempt,
		Preflight: func() error {
			if approval != nil {
				return e.preflightDoubleHopRecovery(p, faulted, policy, authority)
			}
			for _, live := range e.endpoints.lives(p) {
				if err := labops.RequireServedEndpoint(e.dataDir, live.Plan.EndpointRoute); err != nil {
					return err
				}
			}

			return nil
		},
		Rebuilt: func(ctx context.Context, s *labops.Session, reserved labops.ReserveResult) error {
			next := map[string]*labops.EndpointLive{}
			lives := e.endpoints.lives(p)
			if approval != nil {
				lives = e.endpoints.recoveryLives(p)
			}

			for id, live := range lives {
				rebuilt, err := s.RecoveredEndpoint(ctx, authority, reserved, live)
				if err != nil {
					return err
				}

				next[id] = rebuilt
			}

			if approval != nil {
				if err := op.step("publish_routes", false); err != nil {
					return err
				}
				return e.endpoints.publishDoubleHop(ctx, p, faulted, next)
			}
			_ = op.step("publish_routes", false)
			e.endpoints.publish(p, next)

			return nil
		},
	}

	var err error
	if approval != nil {
		err = recovery.RunDoubleHop(ctx, representative, *approval)
	} else if err = undrained(faulted); err == nil {
		// Single-hop releases first: a client still on the faulted hold must not outlive it.
		err = recovery.Run(ctx, representative)
	}
	op.finish(ctx, err)

	return err
}

func (e *labEngine) preflightDoubleHopRecovery(p *profileServe, faulted map[string]*labops.EndpointLive,
	policy labops.RecoveryPolicy, authority *control.ReservationAuthority) error {
	if e.policies == nil {
		return errors.New("recovery policy unavailable")
	}
	currentPolicy, err := e.policies.policy(p.profileID)
	if err != nil {
		return err
	}
	if currentPolicy != policy {
		return errors.New("recovery policy changed")
	}
	lives := e.endpoints.recoveryLives(p)
	if len(lives) == 0 {
		return context.Canceled
	}
	if err := undrained(faulted); err != nil {
		return err
	}
	for id, live := range lives {
		if faulted[id] != live {
			return errors.New("served endpoint changed during recovery")
		}
		current, err := labops.ReadDesktopEndpointPlan(e.dataDir, id, authority)
		if err != nil {
			return err
		}
		if current != live.Plan {
			return errors.New("endpoint approval no longer matches")
		}
	}
	return nil
}
