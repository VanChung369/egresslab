package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/desktop/telemetry"
)

func readyRouteFixture(t *testing.T) *engineFixture {
	t.Helper()

	f := newEngineFixture(t, testNamespace)
	f.ops.holds = [][]control.EgressReservation{{f.hold(testNamespace)}}
	f.ops.labs = []control.LabInfo{{ProfileID: f.profileID, Namespace: testNamespace, State: control.LabTunnelConfigured}}
	f.ops.leases = []control.LabLeaseInfo{f.lease(true)}

	return f
}

func TestDesktopObservesDoubleHopAndProjectsBothNodes(t *testing.T) {
	f := readyRouteFixture(t)
	editState(t, f, func(state map[string]any) {
		state["version"] = 2
		state["profiles"].([]any)[0].(map[string]any)["route"] = map[string]any{
			"topology": control.TopologyDoubleHop, "transport": control.TransportDirect,
		}
	})
	f.ops.labs[0].Topology = control.TopologyDoubleHop
	f.ops.leases[0].Topology = control.TopologyDoubleHop
	snapshot := f.engine.Reconcile(context.Background())
	if len(snapshot.Routes) != 1 || snapshot.Routes[0].ObservedTopology != control.TopologyDoubleHop ||
		snapshot.Routes[0].DesiredTopology != control.TopologyDoubleHop || snapshot.Routes[0].State != RouteAttention {
		t.Fatalf("unverified desktop route: %+v", snapshot.Routes)
	}
	view := topologyView([]profileName{{id: f.profileID, name: "Two hops"}}, EndpointView{}, snapshot, RuntimeSnapshot{})
	entry, exit := "hop:"+f.profileID+":entry", "hop:"+f.profileID+":exit"
	found := false
	for _, edge := range view.Edges {
		found = found || edge.From == entry && edge.To == exit
	}
	if !found {
		t.Fatalf("entry-to-exit edge not found: %+v", view)
	}
}

// editState rewrites the profile store on disk, as another writer would.
func editState(t *testing.T, f *engineFixture, change func(state map[string]any)) {
	t.Helper()

	path := filepath.Join(f.dataDir, "state.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}

	change(state)

	if data, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A route is ready only while its profile asks for the topology the helper built, read from disk at
// each round.
func TestRouteReadyNeedsTheProfilesTopology(t *testing.T) {
	single := control.TopologySingleHop

	cases := []struct {
		name    string
		edit    func(t *testing.T, f *engineFixture)
		desired string
	}{
		{"edited to a double hop", func(t *testing.T, f *engineFixture) {
			editState(t, f, func(state map[string]any) {
				profile := state["profiles"].([]any)[0].(map[string]any)
				profile["route"] = map[string]any{"topology": control.TopologyDoubleHop, "transport": control.TransportDirect}
				state["version"] = 2 // the first with routes
			})
		}, control.TopologyDoubleHop},
		{"deleted", func(t *testing.T, f *engineFixture) {
			editState(t, f, func(state map[string]any) { state["profiles"], state["endpoints"] = []any{}, []any{} })
		}, ""},
		{"store unreadable", func(t *testing.T, f *engineFixture) {
			if err := os.WriteFile(filepath.Join(f.dataDir, "state.json"), []byte(`{"version": 9}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"no store", func(_ *testing.T, f *engineFixture) { f.engine.profiles = nil }, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := readyRouteFixture(t)

			last := f.engine.Reconcile(context.Background())
			if tunnel := last.View().Tunnels[0]; tunnel.State != RouteReady || tunnel.DesiredTopology != single ||
				tunnel.ObservedTopology != single || tunnel.VerifiedTopology != single {
				t.Fatalf("before: %+v", tunnel)
			}

			c.edit(t, f)

			refreshed := f.engine.Refresh(context.Background(), last, nil)
			if tunnel := refreshed.View().Tunnels[0]; tunnel.State != RouteAttention || tunnel.ErrorCode != "" ||
				tunnel.DesiredTopology != c.desired || tunnel.ObservedTopology != single || tunnel.VerifiedTopology != "" {
				t.Fatalf("after: %+v", tunnel)
			}

			if c.name != "deleted" {
				return
			}

			// The tunnel left without a profile still counts, as a problem.
			view := dashboardView(nil, EndpointView{}, refreshed, RuntimeSnapshot{}, nil, telemetry.Totals{}, []Event{})
			if view.Profiles != (Count{}) || view.Tunnels != (Count{Total: 1, Problem: 1}) || len(view.Incidents) != 1 ||
				view.Incidents[0].Code != "route."+RouteAttention || view.Incidents[0].ProfileID != f.profileID {
				t.Fatalf("dashboard: %+v", view)
			}
		})
	}
}

func TestRouteWithoutALabObservesNoTopology(t *testing.T) {
	f := newEngineFixture(t, "")

	tunnel := f.engine.Reconcile(context.Background()).View().Tunnels[0]
	if tunnel.State != RouteDisconnected || tunnel.DesiredTopology != control.TopologySingleHop ||
		tunnel.ObservedTopology != "" || tunnel.VerifiedTopology != "" {
		t.Fatalf("%+v", tunnel)
	}
}

// A view between rounds reads ready only for the topology the profile asks for now.
func TestViewsReadTheProfilesHeldNow(t *testing.T) {
	store, err := control.NewStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	one, err := store.CreateProfile("One")
	if err != nil {
		t.Fatal(err)
	}

	two, err := store.CreateProfileWithRoute("Two", control.RouteDefinition{Topology: control.TopologyDoubleHop,
		Transport: control.TransportDirect})
	if err != nil {
		t.Fatal(err)
	}

	single := control.TopologySingleHop
	built := func(id, state, desired string) ProfileRoute {
		return ProfileRoute{ProfileID: id, State: state, DesiredTopology: desired, ObservedTopology: single}
	}

	last := Snapshot{Routes: []ProfileRoute{
		built(one.ID, RouteReady, single),
		built(two.ID, RouteReady, single), // its round ran before the edit
		built("profile_ffffffffffffffff", RouteReady, single),
		built("profile_eeeeeeeeeeeeeeee", RouteAttention, ""), // the store unread at its round
	}}

	want := []ProfileRoute{
		built(one.ID, RouteReady, single),
		built(two.ID, RouteAttention, control.TopologyDoubleHop),
		built("profile_ffffffffffffffff", RouteAttention, ""),
		built("profile_eeeeeeeeeeeeeeee", RouteAttention, ""),
	}

	if got := (endpointAccess{profiles: store}).current(last); !reflect.DeepEqual(got.Routes, want) {
		t.Fatalf("got %+v", got.Routes)
	}

	if last.Routes[1].State != RouteReady {
		t.Fatal("changed the last snapshot")
	}

	if got := (endpointAccess{}).current(last); !reflect.DeepEqual(got, last) {
		t.Fatalf("without a store: %+v", got.Routes)
	}
}

// Every view of the routes reads the snapshot against the profiles held now.
func TestRouteViewsUseTheProfilesHeldNow(t *testing.T) {
	store, err := control.NewStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Edited to a double hop after the snapshot's round.
	profile, err := store.CreateProfileWithRoute("Two", control.RouteDefinition{Topology: control.TopologyDoubleHop,
		Transport: control.TransportDirect})
	if err != nil {
		t.Fatal(err)
	}

	at := time.Unix(100, 0).UTC()
	engine := &fakeEngine{snapshot: Snapshot{ObservedAt: &at,
		Routes: []ProfileRoute{{ProfileID: profile.ID, RuntimeID: testRuntime, LabState: control.LabTunnelConfigured,
			ReservationID: testHold, State: RouteReady, DesiredTopology: control.TopologySingleHop,
			ObservedTopology: control.TopologySingleHop}},
		Reservations: []ReservedIP{{ID: testHold, ProfileID: profile.ID, RuntimeID: testRuntime, EgressIPv4: "192.0.2.10"}},
	}}

	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), engine, gate, time.Now, nil)
	t.Cleanup(m.Wait)
	m.Wait()

	access := testEndpointAccess(t)
	access.profiles = store
	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), access, testTargets(), nil, http.NotFoundHandler())

	for _, path := range []string{"/routes", "/dashboard", "/topology", "/ip-status"} {
		rec := serve(t, h, http.MethodGet, path, "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `attention"`) ||
			strings.Contains(rec.Body.String(), `ready"`) {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}
