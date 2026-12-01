package helperipc

import "context"

type activeTrafficWindow struct {
	cancel context.CancelFunc
}

// registerTrafficWindow ties a window's context to the safety transitions: under safety.mu, a window
// is either registered before a shutdown or containment, which then cancels it, or refused. The
// release runs any number of times.
func (s *lifecycleSafety) registerTrafficWindow(parent context.Context) (context.Context, func(), error) {
	ctx, cancel := context.WithCancel(parent)
	window := &activeTrafficWindow{cancel: cancel}

	s.mu.Lock()

	if s.closed || s.blocked || s.ownershipLost || ctx.Err() != nil {
		s.mu.Unlock()
		cancel()

		return nil, nil, errLabAuthorization
	}

	if s.activeWindows == nil {
		s.activeWindows = make(map[*activeTrafficWindow]struct{})
	}

	s.activeWindows[window] = struct{}{}

	s.mu.Unlock()

	release := func() {
		s.mu.Lock()
		delete(s.activeWindows, window)
		s.mu.Unlock()

		cancel()
	}

	return ctx, release, nil
}

// Called without safety.mu.
func cancelTrafficWindows(windows map[*activeTrafficWindow]struct{}) {
	for window := range windows {
		window.cancel()
	}
}
