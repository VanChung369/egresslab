package helperipc

import (
	"context"
	"sync"
)

// egressMonitorScheduler runs at most one check per profile and at most slotLimit checks at once,
// each on its own goroutine, so a slow probe never delays another profile's check. mu is a leaf: it
// is never held across a probe or together with l.mu.
type egressMonitorScheduler struct {
	mu     sync.Mutex
	active map[string]struct{}
	wg     sync.WaitGroup
}

// dispatch starts the checks of every registered attempt not already being checked. It never waits
// for a running check; a busy profile is skipped until a later dispatch.
func (s *egressMonitorScheduler) dispatch(ctx context.Context, l *LabLifecycle, report func(string, error)) error {
	if l == nil || ctx.Err() != nil || l.safety.isClosed() {
		return nil
	}

	// Membership only: lease fields need the attempt's locks.
	states, err := l.tunnelStates.validatedStatesLocked()
	if err != nil {
		return l.containMonitorRegistryDivergence(ctx)
	}

	for _, state := range states {
		s.start(ctx, l, state, report)
	}

	return nil
}

func (s *egressMonitorScheduler) start(ctx context.Context, l *LabLifecycle, state *profileTunnelState,
	report func(string, error)) {
	if state == nil {
		return
	}

	profileID := state.tunnelProfile

	s.mu.Lock()

	if _, exists := s.active[profileID]; exists || ctx.Err() != nil || len(s.active) >= l.tunnelStates.slotLimit() {
		s.mu.Unlock()
		return
	}

	if s.active == nil {
		s.active = make(map[string]struct{})
	}

	s.active[profileID] = struct{}{}
	s.wg.Add(1)

	s.mu.Unlock()

	go func() {
		defer s.wg.Done()

		renewed, err := l.monitorProfilePreparedOnce(ctx, state)

		if renewed != nil {
			logDetached("Egress monitor healthy: reservation=%s generation=%s ipv4=%s",
				renewed.ReservationID, renewed.TunnelGeneration, renewed.IPv4)
		}

		s.mu.Lock()
		delete(s.active, profileID)
		s.mu.Unlock()

		if report != nil {
			report(profileID, err)
		}
	}()
}

// wait returns once every started check ended. Call it only after the last dispatch.
func (s *egressMonitorScheduler) wait() {
	s.wg.Wait()
}
