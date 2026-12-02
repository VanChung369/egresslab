package helperipc

import "sync"

// A ticket is never reused, so an old waiter cannot end the ticket that replaced it.
type topologyTicket struct {
	teardown  bool
	running   bool
	profileID string // whose operation; empty in unit tests
}

// topologyAdmission holds at most one topology operation (create, connect, disconnect, delete) waiting
// for, or holding, the exclusive l.mu. While it is there, no new shared operation is admitted but
// another profile's monitor check while it waits. mu is never held across other work. Lock order: the profile guard, then mu, then l.mu (TryLock only).
type topologyAdmission struct {
	mu      sync.Mutex
	current *topologyTicket
}

// begin: a teardown may replace a waiting build, never an admitted writer or another teardown.
func (a *topologyAdmission) begin(teardown bool) (*topologyTicket, bool) {
	return a.beginFor(teardown, "")
}

func (a *topologyAdmission) beginFor(teardown bool, profileID string) (*topologyTicket, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if current := a.current; current != nil && (current.running || current.teardown || !teardown) {
		return nil, false
	}

	ticket := &topologyTicket{teardown: teardown, profileID: profileID}
	a.current = ticket

	return ticket, true
}

func (a *topologyAdmission) owns(ticket *topologyTicket) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.current == ticket
}

func (a *topologyAdmission) end(ticket *topologyTicket) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.current == ticket {
		a.current = nil
	}
}

func (a *topologyAdmission) tryReader(coordinator *sync.RWMutex) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.current == nil && coordinator.TryRLock()
}

// tryMonitorReader: another profile's monitor check may enter beside a waiting topology operation, so
// that its health does not expire meanwhile, but never beside an admitted one. The waiting
// operation's own profile has nothing to protect and would only hold its guard.
func (a *topologyAdmission) tryMonitorReader(coordinator *sync.RWMutex, profileID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	if current := a.current; current != nil && (current.running || current.profileID == profileID) {
		return false
	}

	return coordinator.TryRLock()
}

func (a *topologyAdmission) tryWriter(coordinator *sync.RWMutex) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.current == nil && coordinator.TryLock()
}

func (a *topologyAdmission) tryAdmit(ticket *topologyTicket, coordinator *sync.RWMutex) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.current != ticket || ticket.running || !coordinator.TryLock() {
		return false
	}

	ticket.running = true

	return true
}
