package desktop

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

const (
	NodeEndpoint = "endpoint"
	NodeProfile  = "profile"
	NodeRuntime  = "runtime"
	NodeEntryHop = "entry_hop"
	NodeTunnel   = "tunnel"
	NodeExitIP   = "exit_ip"

	HealthOK   = "ok"
	HealthWarn = "warn"
	HealthCrit = "crit"
	HealthIdle = "idle"
)

type TopologyNode struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Label         string `json:"label"`
	Detail        string `json:"detail,omitempty"`
	State         string `json:"state"`
	Health        string `json:"health"`
	ProfileID     string `json:"profile_id,omitempty"`
	RuntimeID     string `json:"runtime_id,omitempty"`
	EndpointID    string `json:"endpoint_id,omitempty"`
	ReservationID string `json:"reservation_id,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"` // the route's or the endpoint's own, as their reads give it
	HopRole       string `json:"hop_role,omitempty"`
}

type TopologyEdge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Health string `json:"health"`
}

// TopologyView: two profiles may share a runtime, never a hold. Nothing stands for an application:
// nothing says which uses an endpoint.
type TopologyView struct {
	ObservedAt *time.Time     `json:"observed_at,omitempty"`
	ErrorCode  string         `json:"error_code,omitempty"`
	Nodes      []TopologyNode `json:"nodes"`
	Edges      []TopologyEdge `json:"edges"`
}

func runtimeHealth(status string) string {
	switch status {
	case RuntimeOnline:
		return HealthOK
	case RuntimeUntrusted:
		return HealthCrit
	case RuntimeUnknown:
		return HealthIdle
	default:
		return HealthWarn
	}
}

func routeHealth(state string) string {
	switch state {
	case RouteReady:
		return HealthOK
	case RouteDisconnected:
		return HealthIdle
	default:
		return HealthWarn
	}
}

func endpointHealth(state string) string {
	switch state {
	case EndpointReady:
		return HealthOK
	case EndpointStopped:
		return HealthIdle
	case EndpointFaulted:
		return HealthCrit
	default:
		return HealthWarn
	}
}

type profileName struct{ id, name string }

func topologyView(profiles []profileName, endpoints EndpointView, snapshot Snapshot, runtimes RuntimeSnapshot) TopologyView {
	out := TopologyView{ObservedAt: snapshot.ObservedAt, ErrorCode: snapshot.errorCode(), Nodes: []TopologyNode{}, Edges: []TopologyEdge{}}

	nodes := map[string]bool{}

	node := func(n TopologyNode) {
		if !nodes[n.ID] {
			nodes[n.ID] = true
			out.Nodes = append(out.Nodes, n)
		}
	}

	edge := func(from, to, health string) {
		out.Edges = append(out.Edges, TopologyEdge{From: from, To: to, Health: health})
	}

	for _, rt := range runtimes.Runtimes {
		node(TopologyNode{ID: "runtime:" + rt.ID, Kind: NodeRuntime, Label: rt.Target, Detail: rt.Provider, State: rt.Status,
			Health: runtimeHealth(rt.Status), RuntimeID: rt.ID})
	}

	routes := map[string]ProfileRoute{}
	for _, r := range snapshot.Routes {
		routes[r.ProfileID] = r
	}

	for _, profile := range profiles {
		route, ok := routes[profile.id]

		state := RouteDisconnected
		if ok {
			state = route.State
		}

		profileNode := "profile:" + profile.id
		node(TopologyNode{ID: profileNode, Kind: NodeProfile, Label: profile.name, State: state, Health: routeHealth(state),
			ProfileID: profile.id, RuntimeID: route.RuntimeID, ReservationID: route.ReservationID, ErrorCode: route.ErrorCode})

		if !ok || route.RuntimeID == "" {
			continue
		}

		runtimeNode := "runtime:" + route.RuntimeID
		if !nodes[runtimeNode] {
			// Bound to a runtime the observer did not list: no longer trusted, or not read yet.
			state, health := RuntimeUntrusted, HealthCrit
			if runtimes.ObservedAt == nil || runtimes.ErrorCode != "" {
				state, health = RuntimeUnknown, HealthIdle
			}

			node(TopologyNode{ID: runtimeNode, Kind: NodeRuntime, Label: route.RuntimeID, State: state, Health: health,
				RuntimeID: route.RuntimeID})
		}

		edge(profileNode, runtimeNode, routeHealth(state))

		next := runtimeNode

		if route.LabState != "" {
			tunnelNode := "tunnel:" + profile.id
			hopRole := ""
			if route.ObservedTopology == control.TopologyDoubleHop {
				entryID := "hop:" + profile.id + ":entry"
				entryNamespace := strings.Replace(route.Namespace, "egresslab-lab-", "egresslab-hop-", 1)
				node(TopologyNode{ID: entryID, Kind: NodeEntryHop, Label: entryNamespace, State: route.LabState,
					Health: routeHealth(state), ProfileID: profile.id, RuntimeID: route.RuntimeID, ErrorCode: route.ErrorCode,
					HopRole: control.RouteStageRoleEntry})
				edge(next, entryID, routeHealth(state))
				next = entryID
				tunnelNode = "hop:" + profile.id + ":exit"
				hopRole = control.RouteStageRoleExit
			}
			node(TopologyNode{ID: tunnelNode, Kind: NodeTunnel, Label: route.Namespace, Detail: route.Generation, State: route.LabState,
				Health: routeHealth(state), ProfileID: profile.id, RuntimeID: route.RuntimeID, ReservationID: route.ReservationID,
				ErrorCode: route.ErrorCode, HopRole: hopRole})
			edge(next, tunnelNode, routeHealth(state))

			next = tunnelNode
		}

		if route.ReservationID != "" {
			ipNode := "exit_ip:" + route.ReservationID
			node(TopologyNode{ID: ipNode, Kind: NodeExitIP, Label: route.EgressIPv4, State: state, Health: routeHealth(state),
				ProfileID: profile.id, RuntimeID: route.RuntimeID, ReservationID: route.ReservationID, ErrorCode: route.ErrorCode})
			edge(next, ipNode, routeHealth(state))
		}
	}

	for _, item := range endpoints.Items {
		endpointNode := "endpoint:" + item.EndpointID
		node(TopologyNode{ID: endpointNode, Kind: NodeEndpoint, Label: item.Name,
			Detail: item.Protocol + " " + item.ListenHost + ":" + strconv.Itoa(item.Port), State: item.State,
			Health: endpointHealth(item.State), ProfileID: item.ProfileID, EndpointID: item.EndpointID, ReservationID: item.ReservationID,
			ErrorCode: item.ErrorCode})

		if nodes["profile:"+item.ProfileID] {
			edge(endpointNode, "profile:"+item.ProfileID, endpointHealth(item.State))
		}
	}

	order := map[string]int{NodeEndpoint: 0, NodeProfile: 1, NodeRuntime: 2, NodeEntryHop: 3, NodeTunnel: 4, NodeExitIP: 5}
	slices.SortStableFunc(out.Nodes, func(a, b TopologyNode) int {
		return cmp.Or(cmp.Compare(order[a.Kind], order[b.Kind]), cmp.Compare(a.Label, b.Label))
	})

	return out
}
