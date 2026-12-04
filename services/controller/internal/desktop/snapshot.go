package desktop

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	RouteReady        = "ready"
	RouteDisconnected = "disconnected"
	RouteAttention    = "attention" // resources exist but do not form a ready route
	RouteUnknown      = "unknown"   // the helper or the journal could not be read
)

// ProfileRoute is what exists for one profile, as the binding, its helper and the journal say.
type ProfileRoute struct {
	ProfileID      string
	RuntimeID      string
	Namespace      string
	LabState       string
	Generation     string // the hold's, once the helper shows its lab
	ReservationID  string
	EgressIPv4     string
	LeasePrepared  bool
	MonitorHealthy bool
	State          string
	ErrorCode      string

	recorded       string // the binding's namespace
	holdNamespace  string
	holdGeneration string
}

// Snapshot is the last reconcile. Reservations come from the journal; Refresh reads the helpers
// again and keeps them.
type Snapshot struct {
	ReconciledAt     *time.Time
	ObservedAt       *time.Time
	Routes           []ProfileRoute
	Reservations     []ReservedIP
	ErrorCode        string
	JournalErrorCode string
}

// clean is a snapshot that read the runtime state, the journal and every helper without an error.
func (s Snapshot) clean() bool {
	if s.ErrorCode != "" || s.JournalErrorCode != "" {
		return false
	}

	for _, r := range s.Routes {
		if r.ErrorCode != "" {
			return false
		}
	}

	return true
}

// The IPC views: IDs, states and the reserved address, never a nonce, key or config.
type (
	ManagedTunnel struct {
		ProfileID  string `json:"profile_id"`
		RuntimeID  string `json:"runtime_id,omitempty"`
		Namespace  string `json:"namespace,omitempty"`
		LabState   string `json:"lab_state,omitempty"`
		Generation string `json:"generation,omitempty"`
		State      string `json:"state"`
		ErrorCode  string `json:"error_code,omitempty"`
	}

	ReservedIP struct {
		ID         string    `json:"id"`
		ProfileID  string    `json:"profile_id"`
		RuntimeID  string    `json:"runtime_id"`
		Namespace  string    `json:"namespace"`
		Generation string    `json:"generation"`
		EgressIPv4 string    `json:"egress_ipv4"`
		ReservedAt time.Time `json:"reserved_at"`
	}

	LeaseStatus struct {
		ProfileID      string `json:"profile_id"`
		ReservationID  string `json:"reservation_id"`
		Prepared       bool   `json:"prepared"`
		MonitorHealthy bool   `json:"monitor_healthy"`
		ErrorCode      string `json:"error_code,omitempty"`
	}

	Listing[T any] struct {
		ObservedAt *time.Time `json:"observed_at,omitempty"`
		Items      []T        `json:"items"`
		ErrorCode  string     `json:"error_code,omitempty"`
	}
)

func (s Snapshot) errorCode() string {
	if s.ErrorCode != "" {
		return s.ErrorCode
	}

	return s.JournalErrorCode
}

func (s Snapshot) Tunnels() Listing[ManagedTunnel] {
	out := Listing[ManagedTunnel]{ObservedAt: s.ObservedAt, Items: []ManagedTunnel{}, ErrorCode: s.errorCode()}

	for _, r := range s.Routes {
		out.Items = append(out.Items, ManagedTunnel{ProfileID: r.ProfileID, RuntimeID: r.RuntimeID, Namespace: r.Namespace,
			LabState: r.LabState, Generation: r.Generation, State: r.State, ErrorCode: r.ErrorCode})
	}

	return out
}

func (s Snapshot) ReservedIPs() Listing[ReservedIP] {
	return Listing[ReservedIP]{ObservedAt: s.ReconciledAt, Items: append([]ReservedIP{}, s.Reservations...),
		ErrorCode: s.JournalErrorCode}
}

// Leases lists every held profile; a lease the helper did not report reads as not prepared.
func (s Snapshot) Leases() Listing[LeaseStatus] {
	out := Listing[LeaseStatus]{ObservedAt: s.ObservedAt, Items: []LeaseStatus{}, ErrorCode: s.errorCode()}

	for _, r := range s.Routes {
		if r.ReservationID == "" {
			continue
		}

		out.Items = append(out.Items, LeaseStatus{ProfileID: r.ProfileID, ReservationID: r.ReservationID,
			Prepared: r.LeasePrepared, MonitorHealthy: r.MonitorHealthy, ErrorCode: r.ErrorCode})
	}

	return out
}

// Reconcile reads the journal and every bound or held profile's helper. It runs at startup and
// after an operation; on the observer's timer only while the last journal read failed.
func (e *labEngine) Reconcile(ctx context.Context) Snapshot {
	return e.reconcile(ctx, nil)
}

func (e *labEngine) reconcile(ctx context.Context, down map[string]string) Snapshot {
	now := e.deps.Now().UTC()
	holds := []ReservedIP{}
	journalCode := ""

	_ = e.within(ctx, nil, e.readTimeout, func(s labOps) error {
		list, err := s.ListReservations()
		if err != nil {
			journalCode = labruntime.ErrorCode(err)
			return err
		}

		for _, hold := range list.Reservations {
			holds = append(holds, ReservedIP{ID: hold.ID, ProfileID: hold.Owner.ProfileID, RuntimeID: hold.Owner.RuntimeID,
				Namespace: hold.Owner.Namespace, Generation: hold.Owner.TunnelGeneration, EgressIPv4: hold.IPv4.String(),
				ReservedAt: hold.ReservedAt})
		}

		return nil
	})

	return e.assemble(ctx, &now, holds, journalCode, down)
}

// Refresh reads the helpers again against the holds of the last reconcile. A runtime in down
// (runtime ID to code) is not called; its routes carry the code.
func (e *labEngine) Refresh(ctx context.Context, last Snapshot, down map[string]string) Snapshot {
	if last.ReconciledAt == nil {
		return last
	}

	if last.JournalErrorCode != "" {
		return e.reconcile(ctx, down)
	}

	return e.assemble(ctx, last.ReconciledAt, last.Reservations, last.JournalErrorCode, down)
}

func (e *labEngine) assemble(ctx context.Context, reconciled *time.Time, holds []ReservedIP, journalCode string,
	down map[string]string) Snapshot {
	now := e.deps.Now().UTC()
	snapshot := Snapshot{ReconciledAt: reconciled, ObservedAt: &now, Routes: []ProfileRoute{}, Reservations: holds,
		JournalErrorCode: journalCode}

	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		snapshot.ErrorCode = "RUNTIME_STATE_UNAVAILABLE"
		return snapshot
	}

	routes := map[string]*ProfileRoute{}

	route := func(profileID, runtimeID string) *ProfileRoute {
		if r, ok := routes[profileID]; ok {
			return r
		}

		r := &ProfileRoute{ProfileID: profileID, RuntimeID: runtimeID}
		routes[profileID] = r

		return r
	}

	for _, binding := range state.Bindings {
		r := route(binding.ProfileID, binding.RuntimeID)
		r.recorded = binding.Namespace
		r.Namespace = binding.Namespace
	}

	for _, hold := range holds {
		r := route(hold.ProfileID, hold.RuntimeID)
		r.ReservationID = hold.ID
		r.EgressIPv4 = hold.EgressIPv4
		r.holdNamespace = hold.Namespace
		r.holdGeneration = hold.Generation
	}

	for _, rt := range state.Runtimes {
		var mine []*ProfileRoute
		for _, r := range routes {
			if r.RuntimeID == rt.ID {
				mine = append(mine, r)
			}
		}

		if code, ok := down[rt.ID]; ok {
			for _, r := range mine {
				r.ErrorCode = code
			}
		} else if len(mine) > 0 {
			e.readHelper(ctx, state, rt, mine)
		}
	}

	for _, r := range routes {
		if r.RuntimeID != "" && r.ErrorCode == "" && !slices.ContainsFunc(state.Runtimes, func(rt control.TrustedRuntime) bool {
			return rt.ID == r.RuntimeID
		}) {
			r.ErrorCode = labruntime.CodeRuntimeUntrusted
		}

		r.State = routeState(r, journalCode == "")
		snapshot.Routes = append(snapshot.Routes, *r)
	}

	slices.SortFunc(snapshot.Routes, func(a, b ProfileRoute) int { return strings.Compare(a.ProfileID, b.ProfileID) })

	return snapshot
}

// readHelper fills in the labs and leases of one runtime's profiles, from its trusted helper only.
func (e *labEngine) readHelper(ctx context.Context, state *control.RuntimeState, rt control.TrustedRuntime, routes []*ProfileRoute) {
	fail := func(err error) {
		for _, r := range routes {
			r.ErrorCode = labruntime.ErrorCode(err)
		}
	}

	provider, err := e.runtimeFor(rt)
	if err != nil {
		fail(err)
		return
	}

	_ = e.within(ctx, provider, e.readTimeout, func(s labOps) error {
		_, info, err := s.CurrentRuntime(state)
		if err == nil {
			err = requireHelperInterface(info)
		}

		if err != nil {
			fail(err)
			return err
		}

		labs, err := s.ListLabs()
		if err != nil {
			fail(err)
			return err
		}

		for _, r := range routes {
			for _, lab := range labs {
				if lab.ProfileID != r.ProfileID {
					continue
				}

				r.Namespace, r.LabState = lab.Namespace, lab.State

				if lab.State != control.LabTunnelConfigured || r.ReservationID == "" {
					break
				}

				lease, err := s.LeaseInfo(r.ProfileID, lab.Namespace)
				if err != nil {
					r.ErrorCode = labruntime.ErrorCode(err)
					break
				}

				r.LeasePrepared = lease.Prepared && lease.ReservationID == r.ReservationID
				r.MonitorHealthy = r.LeasePrepared && lease.Healthy

				// A reconnect in the same lab makes a new generation: the hold's is shown only while
				// the helper holds its lease.
				if r.LeasePrepared && r.holdNamespace == lab.Namespace {
					r.Generation = r.holdGeneration
				}

				break
			}
		}

		return nil
	})
}

func routeState(r *ProfileRoute, journalRead bool) string {
	switch {
	case r.ErrorCode != "" || !journalRead:
		return RouteUnknown
	case r.LabState == "" && r.ReservationID == "":
		return RouteDisconnected
	case r.LabState == control.LabTunnelConfigured && r.ReservationID != "" && r.holdNamespace == r.Namespace &&
		r.recorded == r.Namespace && r.LeasePrepared && r.MonitorHealthy:
		return RouteReady
	default:
		return RouteAttention
	}
}
