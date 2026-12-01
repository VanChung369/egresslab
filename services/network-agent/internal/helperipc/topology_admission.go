package helperipc

import "sync"

// A ticket is never reused, so an old waiter cannot end the ticket that replaced it.
type topologyTicket struct {
	teardown bool
	running  bool
}

// topologyAdmission holds at most one topology operation (create, connect, disconnect, delete) waiting
// for, or holding, the exclusive l.mu. While it is there, no new shared operation is admitted. mu is
// never held across other work. Lock order: the profile guard, then mu, then l.mu (TryLock only).
type topologyAdmission struct {
	mu      sync.Mutex
	current *topologyTicket
}

// begin: a teardown may replace a waiting build, never an admitted writer or another teardown.
func (a *topologyAdmission) begin(teardown bool) (*topologyTicket, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if current := a.current; current != nil && (current.running || current.teardown || !teardown) {
		return nil, false
	}

	ticket := &topologyTicket{teardown: teardown}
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
