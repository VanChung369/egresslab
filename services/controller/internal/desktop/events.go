package desktop

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"sync"
	"time"
)

const (
	LevelInfo    = "info"
	LevelWarning = "warning"
	LevelError   = "error"
)

// Event codes are a closed set: the operation ones are "operation.<kind>.<status>", the runtime ones
// "runtime.<status>", the route ones "route.<state>".
const (
	EventControllerStarted = "controller.started"

	EventEndpointStarted = "endpoint.started"
	EventEndpointStopped = "endpoint.stopped"
	EventEndpointFailed  = "endpoint.failed"
	EventEndpointLost    = "endpoint.lost"

	EventReservationAdded   = "reservation.added"
	EventReservationRemoved = "reservation.removed"

	EventRouteFaulted   = "recovery.route_faulted"
	EventRouteReplaced  = "recovery.route_replaced"
	EventRouteLost      = "recovery.route_lost"
	EventRecoveryEnded  = "recovery.stopped"
	EventRecoveryNoMore = "recovery.exhausted"
)

// Event is one structured record of what the controller saw or did. It names resources by ID only:
// never a key, password, WireGuard config, capability, URL or anything a client sent.
type Event struct {
	ID            string    `json:"id"`
	Timestamp     time.Time `json:"timestamp"`
	Level         string    `json:"level"`
	Code          string    `json:"code"`
	ProfileID     string    `json:"profile_id,omitempty"`
	RuntimeID     string    `json:"runtime_id,omitempty"`
	EndpointID    string    `json:"endpoint_id,omitempty"`
	OperationID   string    `json:"operation_id,omitempty"`
	ReservationID string    `json:"reservation_id,omitempty"`
	ErrorCode     string    `json:"error_code,omitempty"`
}

// eventCapacity keeps a read of every event under the IPC's 1 MiB reply, each at its largest.
const eventCapacity = 1000

// eventLog keeps the latest events in a bounded ring, in memory only. Its lock is a leaf: emit is
// called under the registry's and the manager's locks, and calls nothing.
type eventLog struct {
	now func() time.Time

	mu      sync.Mutex
	boot    string
	ring    []Event
	start   int
	next    uint64
	dropped uint64
}

func newEventLog(now func() time.Time) *eventLog {
	var raw [6]byte
	_, _ = rand.Read(raw[:])

	return &eventLog{now: now, boot: hex.EncodeToString(raw[:]), next: 1}
}

// emit records e with the next ID and the time now; a nil log records nothing.
func (l *eventLog) emit(level, code string, e Event) {
	if l == nil {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	e.ID, e.Timestamp, e.Level, e.Code = strconv.FormatUint(l.next, 10), l.now().UTC(), level, code
	l.next++

	if len(l.ring) < eventCapacity {
		l.ring = append(l.ring, e)
		return
	}

	l.ring[l.start] = e
	l.start = (l.start + 1) % eventCapacity
	l.dropped++
}

// EventsView is the events after a sequence number, oldest first. Truncated: some events after it
// were dropped from the ring before this read.
type EventsView struct {
	BootID    string  `json:"boot_id"`
	LastID    uint64  `json:"last_id"`
	Truncated bool    `json:"truncated"`
	Items     []Event `json:"items"`
}

func (l *eventLog) since(after uint64) EventsView {
	l.mu.Lock()
	defer l.mu.Unlock()

	out := EventsView{BootID: l.boot, LastID: l.next - 1, Items: []Event{}}

	ordered := append(append([]Event{}, l.ring[l.start:]...), l.ring[:l.start]...)

	if len(ordered) > 0 {
		first, _ := strconv.ParseUint(ordered[0].ID, 10, 64)
		out.Truncated = after < first-1
	}

	for _, e := range ordered {
		if id, _ := strconv.ParseUint(e.ID, 10, 64); id > after {
			out.Items = append(out.Items, e)
		}
	}

	return out
}

// recent returns the last n events, newest first.
func (l *eventLog) recent(n int) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()

	out := []Event{}

	for i := len(l.ring) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, l.ring[(l.start+i)%len(l.ring)])
	}

	return out
}

// EventLogStatus is the log's state for diagnostics.
type EventLogStatus struct {
	BootID   string `json:"boot_id"`
	Kept     int    `json:"kept"`
	Capacity int    `json:"capacity"`
	Dropped  uint64 `json:"dropped"`
	LastID   uint64 `json:"last_id"`
}

func (l *eventLog) status() EventLogStatus {
	l.mu.Lock()
	defer l.mu.Unlock()

	return EventLogStatus{BootID: l.boot, Kept: len(l.ring), Capacity: eventCapacity, Dropped: l.dropped, LastID: l.next - 1}
}

func operationEventLevel(status OperationStatus) string {
	switch status {
	case OpFailed:
		return LevelError
	case OpUncertain, OpInterrupted:
		return LevelWarning
	default:
		return LevelInfo
	}
}

func (l *eventLog) operation(op Operation) {
	l.emit(operationEventLevel(op.Status), "operation."+string(op.Kind)+"."+string(op.Status), Event{
		ProfileID: op.ProfileID, RuntimeID: op.RuntimeID, EndpointID: op.EndpointID, OperationID: op.ID, ErrorCode: op.ErrorCode,
	})
}

func runtimeEventLevel(status string) string {
	switch status {
	case RuntimeOnline:
		return LevelInfo
	case RuntimeUntrusted:
		return LevelError
	default:
		return LevelWarning
	}
}

// runtimes records each runtime whose status changed since previous, the last snapshot that read
// the trusted runtimes, or that is new. A snapshot that could not read them has none to compare.
func (l *eventLog) runtimes(previous, current RuntimeSnapshot) {
	if current.ErrorCode != "" {
		return
	}

	before := map[string]string{}
	for _, rt := range previous.Runtimes {
		before[rt.ID] = rt.Status
	}

	for _, rt := range current.Runtimes {
		if status, ok := before[rt.ID]; !ok || status != rt.Status {
			l.emit(runtimeEventLevel(rt.Status), "runtime."+rt.Status, Event{RuntimeID: rt.ID})
		}
	}
}

func routeEventLevel(state string) string {
	switch state {
	case RouteReady, RouteDisconnected:
		return LevelInfo
	default:
		return LevelWarning
	}
}

// routes records each profile route whose state changed since previous, the last snapshot that read
// the bindings, or that is new. A snapshot that could not read them has no routes to compare.
func (l *eventLog) routes(previous, current Snapshot) {
	if l == nil || current.ObservedAt == nil || current.ErrorCode != "" {
		return
	}

	before := map[string]ProfileRoute{}
	for _, r := range previous.Routes {
		before[r.ProfileID] = r
	}

	for _, r := range current.Routes {
		old, known := before[r.ProfileID]

		if !known || old.State != r.State {
			l.emit(routeEventLevel(r.State), "route."+r.State, Event{ProfileID: r.ProfileID, RuntimeID: r.RuntimeID,
				ReservationID: r.ReservationID, ErrorCode: r.ErrorCode})
		}
	}
}

// holds records the holds added or removed since held, the last snapshot that read the journal.
func (l *eventLog) holds(held, current Snapshot) {
	if l == nil {
		return
	}

	added, removed := holdChanges(held, current)

	for _, hold := range added {
		l.emit(LevelInfo, EventReservationAdded, Event{ProfileID: hold.ProfileID, RuntimeID: hold.RuntimeID, ReservationID: hold.ID})
	}

	for _, hold := range removed {
		l.emit(LevelInfo, EventReservationRemoved, Event{ProfileID: hold.ProfileID, RuntimeID: hold.RuntimeID, ReservationID: hold.ID})
	}
}

// holdChanges compares two snapshots that both read the journal; a first snapshot would report every
// existing hold as new. A snapshot that could not read the journal says nothing about holds.
func holdChanges(previous, current Snapshot) (added, removed []ReservedIP) {
	if previous.ObservedAt == nil || current.ObservedAt == nil || previous.JournalErrorCode != "" || current.JournalErrorCode != "" {
		return nil, nil
	}

	before := map[string]bool{}
	for _, hold := range previous.Reservations {
		before[hold.ID] = true
	}

	after := map[string]bool{}

	for _, hold := range current.Reservations {
		after[hold.ID] = true

		if !before[hold.ID] {
			added = append(added, hold)
		}
	}

	for _, hold := range previous.Reservations {
		if !after[hold.ID] {
			removed = append(removed, hold)
		}
	}

	return added, removed
}
