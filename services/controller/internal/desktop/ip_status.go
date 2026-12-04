package desktop

import (
	"slices"
	"sync"
	"time"
)

const (
	IPReserved      = "reserved"
	IPReleased      = "released"
	IPCheckMatched  = "check_matched"
	IPCheckMismatch = "check_mismatch"
	IPCheckFailed   = "check_failed"
)

// IPHistoryEntry is one thing this controller saw happen to an exit address. The history lives in
// memory: a restart keeps only what the journal still holds.
type IPHistoryEntry struct {
	At            time.Time `json:"at"`
	Kind          string    `json:"kind"`
	ProfileID     string    `json:"profile_id,omitempty"`
	RuntimeID     string    `json:"runtime_id,omitempty"`
	ReservationID string    `json:"reservation_id,omitempty"`
	EndpointID    string    `json:"endpoint_id,omitempty"`
	EgressIPv4    string    `json:"egress_ipv4,omitempty"`
	ErrorCode     string    `json:"error_code,omitempty"`
}

const ipHistoryCapacity = 500

type ipHistory struct {
	mu      sync.Mutex
	entries []IPHistoryEntry
	seeded  bool
}

func (h *ipHistory) add(e IPHistoryEntry) {
	h.entries = append(h.entries, e)

	if len(h.entries) > ipHistoryCapacity {
		h.entries = slices.Delete(h.entries, 0, len(h.entries)-ipHistoryCapacity)
	}
}

// routes records the holds that appeared or went since held, the last snapshot that read the journal.
// The first snapshot that reads it adds the holds it found, at the time each was reserved.
func (h *ipHistory) routes(held, current Snapshot) {
	if h == nil || current.ObservedAt == nil || current.JournalErrorCode != "" {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if !h.seeded {
		h.seeded = true

		for _, hold := range current.Reservations {
			h.add(IPHistoryEntry{At: hold.ReservedAt, Kind: IPReserved, ProfileID: hold.ProfileID, RuntimeID: hold.RuntimeID,
				ReservationID: hold.ID, EgressIPv4: hold.EgressIPv4})
		}

		return
	}

	added, removed := holdChanges(held, current)

	for _, hold := range added {
		h.add(IPHistoryEntry{At: hold.ReservedAt, Kind: IPReserved, ProfileID: hold.ProfileID, RuntimeID: hold.RuntimeID,
			ReservationID: hold.ID, EgressIPv4: hold.EgressIPv4})
	}

	// When it was released is not known: when it was first seen gone is.
	for _, hold := range removed {
		h.add(IPHistoryEntry{At: *current.ObservedAt, Kind: IPReleased, ProfileID: hold.ProfileID, RuntimeID: hold.RuntimeID,
			ReservationID: hold.ID, EgressIPv4: hold.EgressIPv4})
	}
}

func (h *ipHistory) check(e IPHistoryEntry) {
	if h == nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.add(e)
}

// list returns the history newest first.
func (h *ipHistory) list() []IPHistoryEntry {
	h.mu.Lock()
	defer h.mu.Unlock()

	out := append([]IPHistoryEntry{}, h.entries...)
	slices.SortStableFunc(out, func(a, b IPHistoryEntry) int { return b.At.Compare(a.At) })

	return out
}

// IPStatus is one hold's exit address and what verifies it: the helper's probe before the reserve,
// its lease monitor now, and the connection checks this controller ran through the hold's endpoints.
type IPStatus struct {
	ReservationID  string          `json:"reservation_id"`
	ProfileID      string          `json:"profile_id"`
	RuntimeID      string          `json:"runtime_id"`
	Namespace      string          `json:"namespace"`
	Generation     string          `json:"generation"`
	EgressIPv4     string          `json:"egress_ipv4"`
	ReservedAt     time.Time       `json:"reserved_at"`
	ProbedAt       time.Time       `json:"probed_at"`
	RouteState     string          `json:"route_state"`
	LeasePrepared  bool            `json:"lease_prepared"`
	MonitorHealthy bool            `json:"monitor_healthy"`
	EndpointIDs    []string        `json:"endpoint_ids"`
	LastCheck      *IPHistoryEntry `json:"last_check,omitempty"`
}

// IPStatusView judges the holds by the routes read at ObservedAt.
type IPStatusView struct {
	ObservedAt *time.Time       `json:"observed_at,omitempty"`
	ErrorCode  string           `json:"error_code,omitempty"`
	Items      []IPStatus       `json:"items"`
	History    []IPHistoryEntry `json:"history"`
}

func ipStatusView(snapshot Snapshot, endpoints EndpointView, history []IPHistoryEntry) IPStatusView {
	out := IPStatusView{ObservedAt: snapshot.ObservedAt, ErrorCode: snapshot.errorCode(), Items: []IPStatus{}, History: history}

	routes := map[string]ProfileRoute{}
	for _, r := range snapshot.Routes {
		routes[r.ProfileID] = r
	}

	for _, hold := range snapshot.Reservations {
		item := IPStatus{ReservationID: hold.ID, ProfileID: hold.ProfileID, RuntimeID: hold.RuntimeID, Namespace: hold.Namespace,
			Generation: hold.Generation, EgressIPv4: hold.EgressIPv4, ReservedAt: hold.ReservedAt, ProbedAt: hold.ProbedAt,
			RouteState: RouteUnknown, EndpointIDs: []string{}}

		if route, ok := routes[hold.ProfileID]; ok && route.ReservationID == hold.ID {
			item.RouteState, item.LeasePrepared, item.MonitorHealthy = route.State, route.LeasePrepared, route.MonitorHealthy
		}

		for _, endpoint := range endpoints.Items {
			if endpoint.ReservationID == hold.ID {
				item.EndpointIDs = append(item.EndpointIDs, endpoint.EndpointID)
			}
		}

		// history is newest first.
		for i := range history {
			entry := history[i]
			if entry.ReservationID == hold.ID && (entry.Kind == IPCheckMatched || entry.Kind == IPCheckMismatch || entry.Kind == IPCheckFailed) {
				item.LastCheck = &entry
				break
			}
		}

		out.Items = append(out.Items, item)
	}

	return out
}
