package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var doubleHop = RouteDefinition{Topology: TopologyDoubleHop, Transport: TransportDirect}

func stateFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestStoreRoutes(t *testing.T) {
	// validStateJSON is byte for byte what the writer from before routes wrote for it.
	path := writeState(t, validStateJSON)

	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	before := store.Profiles()[0]

	// The default, spelled out or not, is stored as nothing: the state reads as it did before routes.
	plain, err := store.CreateProfileWithRoute("Plain", RouteDefinition{Topology: TopologySingleHop, Transport: TransportDirect})
	if err != nil {
		t.Fatal(err)
	}

	if plain.Route != (RouteDefinition{}) || !plain.SingleHop() {
		t.Fatalf("default route stored as %+v", plain.Route)
	}

	if err := store.DeleteProfile(plain.ID); err != nil {
		t.Fatal(err)
	}

	if got := stateFile(t, path); got != validStateJSON {
		t.Fatalf("state without routes changed:\n%s\nwant\n%s", got, validStateJSON)
	}

	chain, err := store.CreateProfileWithRoute("Chain", doubleHop)
	if err != nil {
		t.Fatal(err)
	}

	labelled := RouteDefinition{Topology: TopologySingleHop, Transport: TransportDirect, ProviderMultiHop: true}

	provider, err := store.CreateProfileWithRoute("Provider", labelled)
	if err != nil {
		t.Fatal(err)
	}

	routed := stateFile(t, path)
	if !strings.Contains(routed, `"version": 2`) || !strings.Contains(routed, `"topology": "double_hop"`) {
		t.Fatalf("routed state:\n%s", routed)
	}

	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]RouteDefinition{before.ID: {}, chain.ID: doubleHop, provider.ID: labelled}
	for _, p := range reloaded.Profiles() {
		if p.Route != want[p.ID] {
			t.Errorf("%s: route %+v, want %+v", p.Name, p.Route, want[p.ID])
		}
	}

	if chain.SingleHop() || !provider.SingleHop() || !before.SingleHop() {
		t.Fatal("SingleHop disagrees with the routes")
	}

	for _, id := range []string{chain.ID, provider.ID} {
		if err := reloaded.DeleteProfile(id); err != nil {
			t.Fatal(err)
		}
	}

	if got := stateFile(t, path); got != validStateJSON {
		t.Fatalf("state after the routed profiles went:\n%s\nwant\n%s", got, validStateJSON)
	}
}

func TestStoreRefusesInvalidRoutes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")

	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	for name, route := range map[string]RouteDefinition{
		"unknown topology":     {Topology: "triple_hop", Transport: TransportDirect},
		"no topology":          {Transport: TransportDirect},
		"no transport":         {Topology: TopologyDoubleHop},
		"another transport":    {Topology: TopologySingleHop, Transport: "obfuscated"},
		"provider on two hops": {Topology: TopologyDoubleHop, Transport: TransportDirect, ProviderMultiHop: true},
		"provider label alone": {ProviderMultiHop: true},
	} {
		if _, err := store.CreateProfileWithRoute("Refused", route); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}

	if len(store.Profiles()) != 0 {
		t.Fatal("a refused profile was kept")
	}

	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused profile was saved: %v", err)
	}
}

func TestNewStoreChecksStoredRoutes(t *testing.T) {
	routed := strings.Replace(validStateJSON, `"kill_switch_required": true,`,
		`"kill_switch_required": true, "route": {"topology": "double_hop", "transport": "direct"},`, 1)
	version2 := strings.Replace(routed, `"version": 1`, `"version": 2`, 1)

	store, err := NewStore(writeState(t, version2))
	if err != nil {
		t.Fatal(err)
	}

	if got := store.Profiles()[0].Route; got != doubleHop {
		t.Fatalf("route read as %+v", got)
	}

	if _, err := NewStore(writeState(t, strings.Replace(validStateJSON, `"version": 1`, `"version": 2`, 1))); err != nil {
		t.Fatalf("version 2 without routes: %v", err)
	}

	// Any route key must spell a whole route: these would otherwise read as the default, which a
	// reader from before routes refuses as an unknown field, or as one of two values.
	route := func(version int, route string) string {
		return strings.Replace(strings.Replace(validStateJSON, `"version": 1`, fmt.Sprintf(`"version": %d`, version), 1),
			`"kill_switch_required": true,`, `"kill_switch_required": true, "route": `+route+`,`, 1)
	}

	refused := map[string]string{
		"null route":            route(1, `null`),
		"null route, version 2": route(2, `null`),
		"empty route":           route(1, `{}`),
		"empty route, v2":       route(2, `{}`),
		"empty strings":         route(1, `{"topology": "", "transport": ""}`),
		"empty strings, v2":     route(2, `{"topology": "", "transport": ""}`),
		"no transport":          route(2, `{"topology": "double_hop"}`),
		"null field":            route(2, `{"topology": "double_hop", "transport": "direct", "provider_multi_hop": null}`),
		"repeated topology":     route(2, `{"topology": "single_hop", "topology": "double_hop", "transport": "direct"}`),
		"flag not a bool":       route(2, `{"topology": "single_hop", "transport": "direct", "provider_multi_hop": "yes"}`),
		"route not an object":   route(2, `"double_hop"`),
		"repeated route": route(2, `{"topology": "double_hop", "transport": "direct"}, `+
			`"route": {"topology": "single_hop", "transport": "direct", "provider_multi_hop": true}`),
		"repeated version": strings.Replace(validStateJSON, `"version": 1,`, `"version": 2, "version": 1,`, 1),
		"route and Route": route(2, `{"topology": "double_hop", "transport": "direct"}, `+
			`"Route": {"topology": "single_hop", "transport": "direct", "provider_multi_hop": true}`),
		// U+212A KELVIN SIGN folds to k, as encoding/json matches field names.
		"Kelvin sign": strings.Replace(validStateJSON, `"kill_switch_required": true,`,
			`"kill_switch_required": true, "`+string(rune(0x212a))+`ill_switch_required": true,`, 1),
		"route in version 1":   routed,
		"default spelled out":  strings.Replace(version2, `"double_hop"`, `"single_hop"`, 1),
		"unknown topology":     strings.Replace(version2, `"double_hop"`, `"triple_hop"`, 1),
		"another transport":    strings.Replace(version2, `"direct"`, `"obfuscated"`, 1),
		"provider on two hops": strings.Replace(version2, `"transport": "direct"`, `"transport": "direct", "provider_multi_hop": true`, 1),
		"unknown route field":  strings.Replace(version2, `"transport": "direct"`, `"transport": "direct", "hops": []`, 1),
		"newer version":        strings.Replace(version2, `"version": 2`, `"version": 3`, 1),
		"version 0":            strings.Replace(validStateJSON, `"version": 1`, `"version": 0`, 1),
	}

	for name, contents := range refused {
		if contents == version2 || contents == validStateJSON {
			t.Fatalf("%s: replacement did not apply", name)
		}

		if _, err := NewStore(writeState(t, contents)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAPICreatesRoutedProfiles(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer((&API{Store: store, Started: time.Now()}).Handler())
	defer ts.Close()

	post := func(body string) (int, map[string]any) {
		t.Helper()

		resp, err := ts.Client().Post(ts.URL+"/api/v1/profiles", "application/json", bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()

		data, _ := io.ReadAll(resp.Body)

		var reply map[string]any
		if err := json.Unmarshal(data, &reply); err != nil {
			t.Fatalf("reply %s: %v", data, err)
		}

		return resp.StatusCode, reply
	}

	status, reply := post(`{"name": "Plain"}`)
	if _, has := reply["route"]; status != http.StatusCreated || has {
		t.Fatalf("plain profile: %d %v", status, reply)
	}

	status, reply = post(`{"name": "Chain", "route": {"topology": "double_hop", "transport": "direct"}}`)
	route, _ := reply["route"].(map[string]any)
	if status != http.StatusCreated || route["topology"] != TopologyDoubleHop || route["transport"] != TransportDirect {
		t.Fatalf("double-hop profile: %d %v", status, reply)
	}

	// A route of the wrong shape is bad JSON; one of the right shape that names no supported route is
	// a validation error.
	for name, test := range map[string]struct{ body, code string }{
		"unknown topology":  {`{"name": "Bad", "route": {"topology": "triple_hop", "transport": "direct"}}`, CodeValidation},
		"provider two hops": {`{"name": "Bad", "route": {"topology": "double_hop", "transport": "direct", "provider_multi_hop": true}}`, CodeValidation},
		"unknown field":     {`{"name": "Bad", "route": {"topology": "double_hop", "transport": "direct", "hops": []}}`, CodeBadJSON},
		"null route":        {`{"name": "Bad", "route": null}`, CodeBadJSON},
		"empty route":       {`{"name": "Bad", "route": {}}`, CodeBadJSON},
		"empty strings":     {`{"name": "Bad", "route": {"topology": "", "transport": ""}}`, CodeBadJSON},
		"repeated topology": {`{"name": "Bad", "route": {"topology": "double_hop", "topology": "single_hop", "transport": "direct"}}`, CodeBadJSON},
		"repeated route": {`{"name": "Bad", "route": {"topology": "double_hop", "transport": "direct"}, ` +
			`"route": {"topology": "single_hop", "transport": "direct", "provider_multi_hop": true}}`, CodeBadJSON},
		"repeated name": {`{"name": "Bad", "name": "Worse"}`, CodeBadJSON},
		"route and Route": {`{"name": "Bad", "route": {"topology": "double_hop", "transport": "direct"}, ` +
			`"Route": {"topology": "single_hop", "transport": "direct", "provider_multi_hop": true}}`, CodeBadJSON},
	} {
		status, reply := post(test.body)
		failure, _ := reply["error"].(map[string]any)

		if status != http.StatusBadRequest || failure["code"] != test.code {
			t.Errorf("%s: %d %v", name, status, reply)
		}
	}

	if len(store.Profiles()) != 2 {
		t.Fatalf("profiles: %+v", store.Profiles())
	}
}
