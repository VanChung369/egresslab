package desktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	RouteReady        = "ready"
	RouteDisconnected = "disconnected"
	RouteAttention    = "attention" // resources exist but do not form a ready route
	RouteUnknown      = "unknown"   // the helper or the journal could not be read

	CodeReservationKeyMissing = "RESERVATION_KEY_MISSING"
)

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

	DesiredTopology  string // the profile's; "" when the profile or the store cannot be read
	ObservedTopology string // the one the helper built; "" while it shows no lab

	recorded        string // the binding's namespace
	recordedEpoch   string // the binding's helper epoch
	runtimeKey      string // pinned at trust-runtime
	helperEpoch     string // of the helper that answered
	helperInterface int
	holdRuntime     string
	holdEpoch       string
	holdKey         string
	holdNamespace   string
	holdGeneration  string
}

// owned: the binding, the hold and the helper that answered name one owner: the bound runtime and
// its pinned key, the bound lab, and the helper process running now.
func (r *ProfileRoute) owned() bool {
	return r.ReservationID != "" && r.holdRuntime == r.RuntimeID && r.runtimeKey != "" && r.holdKey == r.runtimeKey &&
		r.holdNamespace == r.Namespace && r.recorded == r.Namespace &&
		r.helperEpoch != "" && r.recordedEpoch == r.helperEpoch && r.holdEpoch == r.helperEpoch
}

func (r *ProfileRoute) doubleHopHealthy() bool {
	return r.ErrorCode == "" && r.LabState == control.LabTunnelConfigured &&
		r.DesiredTopology == control.TopologyDoubleHop && r.ObservedTopology == control.TopologyDoubleHop &&
		r.helperInterface >= control.LabRouteMonitorInterface &&
		r.owned() && r.LeasePrepared && r.MonitorHealthy &&
		control.ValidLabTunnelGeneration(r.Generation) && r.Generation == r.holdGeneration
}

func (r *ProfileRoute) monitorOnlyHealthy() bool {
	return r.State == RouteAttention && r.doubleHopHealthy() && r.helperInterface < control.LabRouteTrafficInterface
}

type Snapshot struct {
	ObservedAt       *time.Time
	Routes           []ProfileRoute
	Reservations     []ReservedIP
	ErrorCode        string
	JournalErrorCode string
}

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

// The IPC view never carries a nonce, key or config.
type (
	ManagedTunnel struct {
		ProfileID   string `json:"profile_id"`
		RuntimeID   string `json:"runtime_id,omitempty"`
		Namespace   string `json:"namespace,omitempty"`
		LabState    string `json:"lab_state,omitempty"`
		Generation  string `json:"generation,omitempty"`
		State       string `json:"state"`
		ErrorCode   string `json:"error_code,omitempty"`
		MonitorOnly bool   `json:"monitor_only,omitempty"`

		DesiredTopology  string `json:"desired_topology,omitempty"`
		ObservedTopology string `json:"observed_topology,omitempty"`
		VerifiedTopology string `json:"verified_topology,omitempty"` // set only while ready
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

	// RouteView takes tunnels, holds and leases from one snapshot, so they never disagree.
	RouteView struct {
		ObservedAt    *time.Time      `json:"observed_at,omitempty"`
		Tunnels       []ManagedTunnel `json:"tunnels"`
		Reservations  []ReservedIP    `json:"reservations"`
		Leases        []LeaseStatus   `json:"leases"`
		TunnelImports []TunnelImport  `json:"tunnel_imports,omitempty"`
		ErrorCode     string          `json:"error_code,omitempty"`
	}
)

// against checks the current profile topology before publishing the previous observation.
func (s Snapshot) against(topologies map[string]string) Snapshot {
	s.Routes = slices.Clone(s.Routes)

	for i := range s.Routes {
		r := &s.Routes[i]
		desired := topologies[r.ProfileID]
		if r.State == RouteReady && desired != r.ObservedTopology {
			r.State = RouteAttention
		}
		r.DesiredTopology = desired
	}

	return s
}

func (s Snapshot) errorCode() string {
	if s.ErrorCode != "" {
		return s.ErrorCode
	}

	return s.JournalErrorCode
}

// View reads a lease the helper did not report as not prepared.
func (s Snapshot) View() RouteView {
	out := RouteView{ObservedAt: s.ObservedAt, Tunnels: []ManagedTunnel{}, Reservations: append([]ReservedIP{}, s.Reservations...),
		Leases: []LeaseStatus{}, ErrorCode: s.errorCode()}

	for _, r := range s.Routes {
		tunnel := ManagedTunnel{ProfileID: r.ProfileID, RuntimeID: r.RuntimeID, Namespace: r.Namespace, LabState: r.LabState,
			Generation: r.Generation, State: r.State, ErrorCode: r.ErrorCode, DesiredTopology: r.DesiredTopology,
			ObservedTopology: r.ObservedTopology,
			MonitorOnly:      s.ErrorCode == "" && s.JournalErrorCode == "" && r.monitorOnlyHealthy()}
		if r.State == RouteReady {
			tunnel.VerifiedTopology = r.ObservedTopology
		}

		out.Tunnels = append(out.Tunnels, tunnel)

		if r.ReservationID != "" {
			out.Leases = append(out.Leases, LeaseStatus{ProfileID: r.ProfileID, ReservationID: r.ReservationID,
				Prepared: r.LeasePrepared, MonitorHealthy: r.MonitorHealthy, ErrorCode: r.ErrorCode})
		}
	}

	return out
}

func (e *labEngine) Reconcile(ctx context.Context) Snapshot {
	return e.reconcile(ctx, nil)
}

func (e *labEngine) reconcile(ctx context.Context, down map[string]string) Snapshot {
	var list labops.ReservationListResult

	journalCode := ""

	_ = e.within(ctx, nil, e.readTimeout, func(s labOps) error {
		read, err := s.ListReservations()
		if err != nil {
			if errors.Is(err, keystore.ErrNoKey) {
				journalCode = CodeReservationKeyMissing
			} else {
				journalCode = labruntime.ErrorCode(err)
			}
			return err
		}

		list = read

		return nil
	})

	return e.assemble(ctx, list, journalCode, down)
}

// Refresh does not call a runtime in down (runtime ID to code); its routes carry the code.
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

	desired := e.profileTopologies()

	for _, r := range routes {
		r.DesiredTopology = desired[r.ProfileID]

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

// readHelper trusts only the runtime's ID and the key pinned at trust-runtime. A lease counts only
// for the journal's authority.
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

	readEnd := time.Now().Add(e.readTimeout)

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
			r.helperInterface = info.Interface

			for _, lab := range labs {
				if lab.ProfileID != r.ProfileID {
					continue
				}

				r.Namespace, r.LabState, r.ObservedTopology = lab.Namespace, lab.State, control.TopologySingleHop
				if lab.Topology == control.TopologyDoubleHop {
					r.ObservedTopology = lab.Topology
				}

				if lab.State != control.LabTunnelConfigured || r.ReservationID == "" {
					break
				}

				lease, err := e.readLease(ctx, s, e.leaseUntil(readEnd), r.ProfileID, lab.Namespace)
				if err != nil {
					r.ErrorCode = labruntime.ErrorCode(err)
					break
				}

				r.LeasePrepared = lease.Prepared && lease.ProfileID == r.ProfileID && lease.Namespace == lab.Namespace &&
					lease.Topology == lab.Topology && lease.ReservationID == r.ReservationID &&
					authority != "" && lease.AuthorityID == authority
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

// leaseReadTail is what a lease read may still take once started: a helper's own wait (3 s; 12 s with
// docs/patches/helper-leaseinfo-wait.patch) and margin.
const leaseReadTail = 20 * time.Second

// leaseUntil gives each route leaseReadWait: a traffic window holds its profile for up to about 10 s,
// longer than the helper waits for it. No retry starts once it could outlast the read.
func (e *labEngine) leaseUntil(readEnd time.Time) time.Time {
	until := time.Now().Add(e.leaseReadWait)
	if last := readEnd.Add(-leaseReadTail); last.Before(until) {
		return last
	}

	return until
}

// readLease asks again while the helper refuses with LAB_BUSY before busyUntil. The helper waits for
// the profile itself, so only a quick refusal waits for labBusyGap.
func (e *labEngine) readLease(ctx context.Context, s labOps, busyUntil time.Time, profileID,
	namespace string) (control.LabLeaseInfo, error) {
	for {
		started := time.Now()

		lease, err := s.LeaseInfo(profileID, namespace)
		if labruntime.ErrorCode(err) != labruntime.CodeLabBusy || !time.Now().Before(busyUntil) {
			return lease, err
		}

		if pause(ctx, e.labBusyGap-time.Since(started)) != nil {
			return lease, err
		}
	}
}

func routeState(r *ProfileRoute, journalRead bool) string {
	switch {
	case r.ErrorCode != "" || !journalRead:
		return RouteUnknown
	case r.LabState == "" && r.ReservationID == "":
		return RouteDisconnected
	case r.LabState == control.LabTunnelConfigured && r.owned() && r.LeasePrepared && r.MonitorHealthy &&
		r.DesiredTopology == control.TopologySingleHop && r.DesiredTopology == r.ObservedTopology:
		return RouteReady
	case r.doubleHopHealthy() && r.helperInterface >= control.LabRouteTrafficInterface:
		return RouteReady
	default:
		return RouteAttention
	}
}
