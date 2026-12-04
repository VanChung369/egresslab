package desktop

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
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
	recordedEpoch  string // the binding's helper epoch
	runtimeKey     string // pinned at trust-runtime
	helperEpoch    string // of the helper that answered
	holdRuntime    string
	holdEpoch      string
	holdKey        string
	holdNamespace  string
	holdGeneration string
}

// owned: the binding, the hold and the helper that answered name one owner: the bound runtime and
// its pinned key, the bound lab, and the helper process running now.
func (r *ProfileRoute) owned() bool {
	return r.ReservationID != "" && r.holdRuntime == r.RuntimeID && r.runtimeKey != "" && r.holdKey == r.runtimeKey &&
		r.holdNamespace == r.Namespace && r.recorded == r.Namespace &&
		r.helperEpoch != "" && r.recordedEpoch == r.helperEpoch && r.holdEpoch == r.helperEpoch
}

// Snapshot is one reconcile: the journal and every helper, read in the same round.
type Snapshot struct {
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

// The IPC view: IDs, states and the reserved address, never a nonce, key or config.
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
		ProbedAt   time.Time `json:"probed_at"` // when the helper's multi-source probe saw the address, before the reserve
	}

	LeaseStatus struct {
		ProfileID      string `json:"profile_id"`
		ReservationID  string `json:"reservation_id"`
		Prepared       bool   `json:"prepared"`
		MonitorHealthy bool   `json:"monitor_healthy"`
		ErrorCode      string `json:"error_code,omitempty"`
	}

	// RouteView is the tunnels, holds and leases of one snapshot, so that they never disagree.
	RouteView struct {
		ObservedAt   *time.Time      `json:"observed_at,omitempty"`
		Tunnels      []ManagedTunnel `json:"tunnels"`
		Reservations []ReservedIP    `json:"reservations"`
		Leases       []LeaseStatus   `json:"leases"`
		ErrorCode    string          `json:"error_code,omitempty"`
	}
)

func (s Snapshot) errorCode() string {
	if s.ErrorCode != "" {
		return s.ErrorCode
	}

	return s.JournalErrorCode
}

// View lists every bound or held profile's route, every hold, and the lease of every held profile;
// a lease the helper did not report reads as not prepared.
func (s Snapshot) View() RouteView {
	out := RouteView{ObservedAt: s.ObservedAt, Tunnels: []ManagedTunnel{}, Reservations: append([]ReservedIP{}, s.Reservations...),
		Leases: []LeaseStatus{}, ErrorCode: s.errorCode()}

	for _, r := range s.Routes {
		out.Tunnels = append(out.Tunnels, ManagedTunnel{ProfileID: r.ProfileID, RuntimeID: r.RuntimeID, Namespace: r.Namespace,
			LabState: r.LabState, Generation: r.Generation, State: r.State, ErrorCode: r.ErrorCode})

		if r.ReservationID != "" {
			out.Leases = append(out.Leases, LeaseStatus{ProfileID: r.ProfileID, ReservationID: r.ReservationID,
				Prepared: r.LeasePrepared, MonitorHealthy: r.MonitorHealthy, ErrorCode: r.ErrorCode})
		}
	}

	return out
}

// Reconcile reads the journal and every bound or held profile's helper, at startup, after an
// operation and on every round of the observer.
func (e *labEngine) Reconcile(ctx context.Context) Snapshot {
	return e.reconcile(ctx, nil)
}

func (e *labEngine) reconcile(ctx context.Context, down map[string]string) Snapshot {
	var list labops.ReservationListResult

	journalCode := ""

	_ = e.within(ctx, nil, e.readTimeout, func(s labOps) error {
		read, err := s.ListReservations()
		if err != nil {
			journalCode = labruntime.ErrorCode(err)
			return err
		}

		list = read

		return nil
	})

	return e.assemble(ctx, list, journalCode, down)
}

// Refresh reconciles again for the observer, once the startup reconcile has run. A runtime in down
// (runtime ID to code) is not called; its routes carry the code.
func (e *labEngine) Refresh(ctx context.Context, last Snapshot, down map[string]string) Snapshot {
	if last.ObservedAt == nil {
		return last
	}

	return e.reconcile(ctx, down)
}

func (e *labEngine) assemble(ctx context.Context, list labops.ReservationListResult, journalCode string,
	down map[string]string) Snapshot {
	now := e.deps.Now().UTC()
	snapshot := Snapshot{ObservedAt: &now, Routes: []ProfileRoute{}, Reservations: []ReservedIP{}, JournalErrorCode: journalCode}

	for _, hold := range list.Reservations {
		snapshot.Reservations = append(snapshot.Reservations, ReservedIP{ID: hold.ID, ProfileID: hold.Owner.ProfileID,
			RuntimeID: hold.Owner.RuntimeID, Namespace: hold.Owner.Namespace, Generation: hold.Owner.TunnelGeneration,
			EgressIPv4: hold.IPv4.String(), ReservedAt: hold.ReservedAt, ProbedAt: hold.ObservedAt})
	}

	state, err := control.LoadRuntimeState(e.dataDir)
	if err != nil {
		snapshot.ErrorCode = control.CodeRuntimeStateUnavailable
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
		r.recorded, r.recordedEpoch = binding.Namespace, binding.HelperEpoch
		r.Namespace = binding.Namespace
	}

	for _, hold := range list.Reservations {
		r := route(hold.Owner.ProfileID, hold.Owner.RuntimeID)
		r.ReservationID, r.EgressIPv4 = hold.ID, hold.IPv4.String()
		r.holdRuntime, r.holdEpoch, r.holdKey = hold.Owner.RuntimeID, hold.Owner.HelperEpoch, hold.PublicKeySHA256
		r.holdNamespace, r.holdGeneration = hold.Owner.Namespace, hold.Owner.TunnelGeneration
	}

	for _, rt := range state.Runtimes {
		var mine []*ProfileRoute
		for _, r := range routes {
			if r.RuntimeID == rt.ID {
				r.runtimeKey = rt.PublicKeySHA256
				mine = append(mine, r)
			}
		}

		if code, ok := down[rt.ID]; ok {
			for _, r := range mine {
				r.ErrorCode = code
			}
		} else if len(mine) > 0 {
			e.readHelper(ctx, state, rt, list.Authority.ID, mine)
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

// readHelper fills in the labs and leases of one runtime's profiles, from its trusted helper only: the
// runtime's ID and the key pinned at trust-runtime. A lease counts only for the journal's authority.
func (e *labEngine) readHelper(ctx context.Context, state *control.RuntimeState, rt control.TrustedRuntime, authority string,
	routes []*ProfileRoute) {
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
			err = labops.RequireSigningRuntime(rt, info)
		}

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
			r.helperEpoch = info.HelperID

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

				r.LeasePrepared = lease.Prepared && lease.ProfileID == r.ProfileID && lease.Namespace == lab.Namespace &&
					lease.ReservationID == r.ReservationID && authority != "" && lease.AuthorityID == authority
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
	case r.LabState == control.LabTunnelConfigured && r.owned() && r.LeasePrepared && r.MonitorHealthy:
		return RouteReady
	default:
		return RouteAttention
	}
}
