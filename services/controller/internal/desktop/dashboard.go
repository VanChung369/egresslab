package desktop

import (
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/desktop/telemetry"
)

// Count is how many resources of a kind exist, and how many of them are healthy or need attention.
type Count struct {
	Total   int `json:"total"`
	Healthy int `json:"healthy"`
	Problem int `json:"problem"`
}

const (
	IncidentRoutesUnread   = "routes.unread"
	IncidentRuntimesUnread = "runtimes.unread"
)

// Incident is a resource that needs attention now, judged from the same reads as the other screens;
// its Code is the resource's kind and state, such as "runtime.unreachable" or "endpoint.faulted".
type Incident struct {
	Level      string `json:"level"`
	Code       string `json:"code"`
	ProfileID  string `json:"profile_id,omitempty"`
	RuntimeID  string `json:"runtime_id,omitempty"`
	EndpointID string `json:"endpoint_id,omitempty"`
	ErrorCode  string `json:"error_code,omitempty"`
}

// DashboardView is one read of everything the overview shows: the routes read at ObservedAt, the
// runtimes at RuntimesObservedAt and the counters at SampledAt.
type DashboardView struct {
	ObservedAt         *time.Time       `json:"observed_at,omitempty"`
	RuntimesObservedAt *time.Time       `json:"runtimes_observed_at,omitempty"`
	SampledAt          *time.Time       `json:"sampled_at,omitempty"`
	ErrorCode          string           `json:"error_code,omitempty"`
	Runtimes           Count            `json:"runtimes"`
	Profiles           Count            `json:"profiles"`
	Tunnels            Count            `json:"tunnels"`
	Endpoints          Count            `json:"endpoints"`
	ExitIPs            Count            `json:"exit_ips"`
	Traffic            telemetry.Totals `json:"traffic"`
	Incidents          []Incident       `json:"incidents"`
	Recent             []Event          `json:"recent"`
}

func dashboardView(profiles []profileName, endpoints EndpointView, snapshot Snapshot, runtimes RuntimeSnapshot,
	sampledAt *time.Time, traffic telemetry.Totals, recent []Event) DashboardView {
	out := DashboardView{ObservedAt: snapshot.ObservedAt, RuntimesObservedAt: runtimes.ObservedAt, SampledAt: sampledAt,
		ErrorCode: snapshot.errorCode(), Traffic: traffic, Incidents: []Incident{}, Recent: recent}

	if snapshot.ObservedAt != nil && snapshot.errorCode() != "" {
		out.Incidents = append(out.Incidents, Incident{Level: LevelWarning, Code: IncidentRoutesUnread, ErrorCode: snapshot.errorCode()})
	}

	if runtimes.ErrorCode != "" {
		out.Incidents = append(out.Incidents, Incident{Level: LevelWarning, Code: IncidentRuntimesUnread, ErrorCode: runtimes.ErrorCode})
	}

	for _, rt := range runtimes.Runtimes {
		out.Runtimes.Total++

		if rt.Status == RuntimeOnline {
			out.Runtimes.Healthy++
			continue
		}

		out.Runtimes.Problem++
		out.Incidents = append(out.Incidents, Incident{Level: runtimeEventLevel(rt.Status), Code: "runtime." + rt.Status, RuntimeID: rt.ID})
	}

	routes := map[string]ProfileRoute{}
	for _, r := range snapshot.Routes {
		routes[r.ProfileID] = r
	}

	for _, profile := range profiles {
		out.Profiles.Total++

		route, ok := routes[profile.id]
		if !ok {
			continue
		}

		switch route.State {
		case RouteReady:
			out.Profiles.Healthy++
		case RouteAttention, RouteUnknown:
			out.Profiles.Problem++
			out.Incidents = append(out.Incidents, Incident{Level: LevelWarning, Code: "route." + route.State, ProfileID: route.ProfileID,
				RuntimeID: route.RuntimeID, ErrorCode: route.ErrorCode})
		}

		if route.LabState != "" {
			out.Tunnels.Total++

			if route.State == RouteReady {
				out.Tunnels.Healthy++
			} else {
				out.Tunnels.Problem++
			}
		}
	}

	ips := map[string]bool{}
	healthy := map[string]bool{}

	for _, hold := range snapshot.Reservations {
		ips[hold.EgressIPv4] = true

		if route, ok := routes[hold.ProfileID]; ok && route.ReservationID == hold.ID && route.State == RouteReady {
			healthy[hold.EgressIPv4] = true
		}
	}

	out.ExitIPs = Count{Total: len(ips), Healthy: len(healthy), Problem: len(ips) - len(healthy)}

	for _, item := range endpoints.Items {
		out.Endpoints.Total++

		switch item.State {
		case EndpointReady:
			out.Endpoints.Healthy++
		case EndpointStopped:
		case EndpointFaulted:
			out.Endpoints.Problem++
			out.Incidents = append(out.Incidents, Incident{Level: LevelError, Code: "endpoint." + item.State, ProfileID: item.ProfileID,
				EndpointID: item.EndpointID, ErrorCode: item.ErrorCode})
		case EndpointDegraded, EndpointRecovering:
			out.Endpoints.Problem++
			out.Incidents = append(out.Incidents, Incident{Level: LevelWarning, Code: "endpoint." + item.State, ProfileID: item.ProfileID,
				EndpointID: item.EndpointID, ErrorCode: item.ErrorCode})
		}
	}

	return out
}
