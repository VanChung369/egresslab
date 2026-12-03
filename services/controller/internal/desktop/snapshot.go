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
	ProfileID      string `json:"profile_id"`
	RuntimeID      string `json:"runtime_id,omitempty"`
	Namespace      string `json:"namespace,omitempty"`
	LabState       string `json:"lab_state,omitempty"`
	ReservationID  string `json:"reservation_id,omitempty"`
	EgressIPv4     string `json:"egress_ipv4,omitempty"`
	LeasePrepared  bool   `json:"lease_prepared"`
	MonitorHealthy bool   `json:"monitor_healthy"`
	State          string `json:"state"`
	ErrorCode      string `json:"error_code,omitempty"`

	recorded      string // the binding's namespace
	holdNamespace string
}

type Snapshot struct {
	ReconciledAt *time.Time     `json:"reconciled_at,omitempty"`
	Routes       []ProfileRoute `json:"routes"`
	ErrorCode    string         `json:"error_code,omitempty"`
}

// Reconcile reads every bound or held profile's resources again. It opens the journal, so it runs
// only after an operation, never on a timer.
func (e *labEngine) Reconcile(ctx context.Context) Snapshot {
	now := e.deps.Now().UTC()
	snapshot := Snapshot{ReconciledAt: &now, Routes: []ProfileRoute{}}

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

	var journal error

	_ = e.within(ctx, nil, e.readTimeout, func(s labOps) error {
		holds, err := s.ListReservations()
		if journal = err; err != nil {
			snapshot.ErrorCode = labruntime.ErrorCode(err)
			return err
		}

		for _, hold := range holds.Reservations {
			r := route(hold.Owner.ProfileID, hold.Owner.RuntimeID)
			r.ReservationID = hold.ID
			r.EgressIPv4 = hold.IPv4.String()
			r.holdNamespace = hold.Owner.Namespace
		}

		return nil
	})

	for _, rt := range state.Runtimes {
		var mine []*ProfileRoute
		for _, r := range routes {
			if r.RuntimeID == rt.ID {
				mine = append(mine, r)
			}
		}

		if len(mine) > 0 {
			e.readHelper(ctx, state, rt, mine)
		}
	}

	for _, r := range routes {
		if r.RuntimeID != "" && r.ErrorCode == "" && !slices.ContainsFunc(state.Runtimes, func(rt control.TrustedRuntime) bool {
			return rt.ID == r.RuntimeID
		}) {
			r.ErrorCode = labruntime.CodeRuntimeUntrusted
		}

		r.State = routeState(r, journal == nil)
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
		if _, _, err := s.CurrentRuntime(state); err != nil {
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
