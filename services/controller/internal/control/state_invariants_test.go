package control

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const invariantProfile = "profile_0123456789abcdef"

// routedStateJSON is validStateJSON at version 2 with a second, double-hop profile.
var routedStateJSON = strings.Replace(strings.Replace(validStateJSON, "\n  ],\n  \"endpoints\"", `,
    {
      "id": "profile_fedcba9876543210",
      "name": "Chain",
      "status": "unconfigured",
      "unique_ip_required": true,
      "kill_switch_required": true,
      "route": {"topology": "double_hop", "transport": "direct"},
      "created_at": "2026-11-20T10:02:00Z"
    }
  ],
  "endpoints"`, 1), `"version": 1`, `"version": 2`, 1)

// Versions 1 and 2 are read as stored: a load writes nothing, and a rename writes the version the
// content needs, never a newer one. A version 2 file left with nothing of version 2 is written as 1
// (TestStateCompatibilitySeparatesStoredAndEffectiveVersions).
func TestStoredVersionsReadWithoutUpgrade(t *testing.T) {
	for version, contents := range map[int]string{1: validStateJSON, 2: routedStateJSON} {
		path := writeState(t, contents)
		store, err := NewStore(path)
		if err != nil || stateFile(t, path) != contents {
			t.Fatalf("version %d: load %v, or the load wrote the file", version, err)
		}
		if _, err := store.RenameProfile(invariantProfile, "Home"); err != nil {
			t.Fatal(err)
		}
		report, err := inspectUnchanged(t, path)
		if err != nil || report.StoredVersion != version {
			t.Fatalf("version %d after a rename: %+v %v", version, report, err)
		}
	}
}

// Renaming a direct profile or setting its runtime changes that field alone: the route stays direct.
func TestDirectProfileKeptByRenameAndUpdate(t *testing.T) {
	store, err := NewStore(writeState(t, validStateJSON))
	if err != nil {
		t.Fatal(err)
	}
	profiles, _ := store.Snapshot()
	want := profiles[0]
	runtime := compatibilityRuntime

	for _, step := range []struct {
		name   string
		change func() (RoutingProfile, error)
		edit   func(*RoutingProfile)
	}{
		{"rename", func() (RoutingProfile, error) { return store.RenameProfile(invariantProfile, "Home") },
			func(p *RoutingProfile) { p.Name = "Home" }},
		{"update", func() (RoutingProfile, error) {
			return store.configureProfile(invariantProfile, profileSettings{Name: "Home", PreferredRuntimeID: &runtime})
		}, func(p *RoutingProfile) { p.PreferredRuntimeID = runtime }},
	} {
		step.edit(&want)
		changed, err := step.change()
		reloaded, loadErr := NewStore(store.path)
		if err != nil || loadErr != nil {
			t.Fatalf("%s: %v %v", step.name, err, loadErr)
		}
		stored, _ := reloaded.Snapshot()
		plan, err := stored[0].Route.TransportPlan()
		if changed != want || stored[0] != want || err != nil || plan.RequireDirect() != nil {
			t.Fatalf("%s: %+v, stored %+v, want %+v", step.name, changed, stored[0], want)
		}
	}
}

// A null, a field the reader does not know or a key given twice is refused at every level of the
// state, as is a version this controller does not write.
func TestStateRefusesNullUnknownAndRepeatedFields(t *testing.T) {
	if _, _, err := loadState(writeState(t, routedStateJSON)); err != nil {
		t.Fatal(err)
	}
	insert := func(after, field string) string { return strings.Replace(routedStateJSON, after, after+" "+field, 1) }
	nulls := map[string]string{
		"null profiles":       `{"version": 1, "profiles": null, "endpoints": []}`,
		"null endpoints":      `{"version": 1, "profiles": [], "endpoints": null}`,
		"null tunnel":         insert(`"name": "Office",`, `"tunnel_id": null,`),
		"null runtime":        insert(`"name": "Office",`, `"preferred_runtime_id": null,`),
		"null authentication": insert(`"protocol": "socks5",`, `"no_authentication": null,`),
	}
	for _, field := range []string{`"version": 2`, `"id": "profile_0123456789abcdef"`, `"name": "Office"`, `"status": "unconfigured"`,
		`"unique_ip_required": true`, `"created_at": "2026-11-20T10:00:00Z"`, `"port": 1080`, `"profile_id": "profile_0123456789abcdef"`} {
		nulls["null "+field] = strings.Replace(routedStateJSON, field, field[:strings.Index(field, ":")]+": null", 1)
	}
	for name, contents := range nulls {
		if _, _, err := loadState(writeState(t, contents)); !errors.Is(err, ErrInvalidState) || !strings.Contains(err.Error(), "null value") {
			t.Errorf("%s: %v", name, err)
		}
	}
	cases := map[string]string{
		"null route":              insert(`"name": "Office",`, `"route": null,`),
		"null route field":        strings.Replace(routedStateJSON, `"transport": "direct"}`, `"transport": null}`, 1),
		"unknown top-level field": insert(`"version": 2,`, `"schema": 3,`),
		"unknown profile field":   insert(`"name": "Office",`, `"credential": "x",`),
		"unknown endpoint field":  insert(`"protocol": "socks5",`, `"password": "x",`),
		"per-hop route":           strings.Replace(routedStateJSON, `"transport": "direct"}`, `"transport": "direct", "hops": {}}`, 1),
		"repeated version":        insert(`"version": 2,`, `"version": 2,`),
		"repeated profile key":    insert(`"name": "Office",`, `"Name": "Office",`),
		"repeated endpoint key":   insert(`"port": 1080,`, `"port": 1080,`),
		"repeated route key":      strings.Replace(routedStateJSON, `"transport": "direct"}`, `"transport": "direct", "transport": "direct"}`, 1),
		"version 3":               strings.Replace(routedStateJSON, `"version": 2`, `"version": 3`, 1),
	}
	maps.Copy(cases, nulls)
	for name, contents := range cases {
		if _, err := inspectUnchanged(t, writeState(t, contents)); err == nil {
			t.Errorf("%s: inspected", name)
		}
		if _, _, err := loadState(writeState(t, contents)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// A save that would take a version 1 state to version 2 and fails leaves the file and the store as they
// were.
func TestFailedVersionChangeKeepsTheState(t *testing.T) {
	path := writeState(t, validStateJSON)
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	profiles, endpoints := store.Snapshot()

	replaceErr := errors.New("simulated replace failure")
	saved := replaceState
	replaceState = func(string, string) error { return replaceErr }
	t.Cleanup(func() { replaceState = saved })

	if _, err := store.CreateProfileWithRoute("Chain", doubleHop); !errors.Is(err, replaceErr) {
		t.Fatalf("create: %v", err)
	}
	after, afterEndpoints := store.Snapshot()
	if stateFile(t, path) != validStateJSON || !slices.Equal(after, profiles) || !slices.Equal(afterEndpoints, endpoints) {
		t.Fatal("a failed save changed the state")
	}
}

// The state's fields are exactly these, so none holds a credential or a key: a new one is reviewed here.
func TestStateHoldsNoSecret(t *testing.T) {
	for typ, want := range map[reflect.Type][]string{
		reflect.TypeFor[snapshot]():        {"version", "profiles", "endpoints"},
		reflect.TypeFor[RouteDefinition](): {"topology", "transport", "provider_multi_hop"},
		reflect.TypeFor[RoutingProfile](): {"id", "name", "tunnel_id", "status", "unique_ip_required", "kill_switch_required",
			"route", "preferred_runtime_id", "created_at"},
		reflect.TypeFor[ProxyEndpoint](): {"id", "name", "protocol", "no_authentication", "listen_host", "port", "profile_id",
			"status", "created_at"},
	} {
		var fields []string
		for i := range typ.NumField() {
			fields = append(fields, strings.Split(typ.Field(i).Tag.Get("json"), ",")[0])
		}
		if !slices.Equal(fields, want) {
			t.Errorf("%s stores %v", typ.Name(), fields)
		}
	}
}

// rejectNull checks the document on its own, not only behind decodeState's earlier checks.
func TestRejectNullRefusesInvalidJSON(t *testing.T) {
	for _, data := range []string{`{"a":1`, `{"a":`, `[1,`, ``} {
		if rejectNull([]byte(data)) == nil {
			t.Errorf("accepted %q", data)
		}
	}
	if err := rejectNull([]byte(`{"a":[1,"x",{"b":false}]}`)); err != nil {
		t.Fatal(err)
	}
}
