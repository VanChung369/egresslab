package control

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const compatibilityRuntime = "runtime_0123456789abcdef0123456789abcdef"

func directoryContents(t *testing.T, dir string) map[string]string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	contents := map[string]string{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		contents[entry.Name()] = string(data)
	}

	return contents
}

// inspectUnchanged fails the test when the inspection changed any file of the state's directory.
func inspectUnchanged(t *testing.T, path string) (StateCompatibility, error) {
	t.Helper()

	before := directoryContents(t, filepath.Dir(path))
	report, err := InspectStateCompatibility(path)
	if !maps.Equal(before, directoryContents(t, filepath.Dir(path))) {
		t.Fatal("the inspection changed the state directory")
	}

	return report, err
}

func TestStateCompatibilityFollowsTheStoredState(t *testing.T) {
	path := writeState(t, validStateJSON)

	report, err := inspectUnchanged(t, path)
	want := StateCompatibility{Exists: true, StoredVersion: 1, EffectiveVersion: 1, Profiles: 1, Endpoints: 1, Compatible: true}
	if err != nil || report != want {
		t.Fatalf("version 1: %+v %v", report, err)
	}

	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	profilesBefore, endpointsBefore := store.Snapshot()
	if _, err := store.CreateProfileWithRoute("Chain", doubleHop); err != nil {
		t.Fatal(err)
	}
	runtime := compatibilityRuntime
	if _, err := store.configureProfile("profile_0123456789abcdef", profileSettings{Name: "Office", PreferredRuntimeID: &runtime}); err != nil {
		t.Fatal(err)
	}

	report, err = inspectUnchanged(t, path)
	want = StateCompatibility{Exists: true, StoredVersion: 2, EffectiveVersion: 2, Profiles: 2, Endpoints: 1,
		DoubleHop: 1, PreferredRuntime: 1, Compatible: true}
	if err != nil || report != want {
		t.Fatalf("version 2: %+v %v", report, err)
	}

	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	profiles, endpoints := reloaded.Snapshot()
	office := profilesBefore[0]
	office.PreferredRuntimeID = compatibilityRuntime
	if len(profiles) != 2 || profiles[0] != office || profiles[1].Route != doubleHop {
		t.Fatalf("profiles after reload: %+v", profiles)
	}
	if len(endpoints) != 1 || endpoints[0] != endpointsBefore[0] {
		t.Fatalf("endpoints after reload: %+v", endpoints)
	}
}

// A version 2 file left with nothing of version 2 is still read; a save would write it as version 1.
func TestStateCompatibilitySeparatesStoredAndEffectiveVersions(t *testing.T) {
	path := writeState(t, strings.Replace(validStateJSON, `"version": 1`, `"version": 2`, 1))

	report, err := inspectUnchanged(t, path)
	want := StateCompatibility{Exists: true, StoredVersion: 2, EffectiveVersion: 1, Profiles: 1, Endpoints: 1, Compatible: true}
	if err != nil || report != want {
		t.Fatalf("%+v %v", report, err)
	}
}

func TestStateCompatibilityOfAMissingStateCreatesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")

	report, err := inspectUnchanged(t, path)
	if err != nil || report != (StateCompatibility{EffectiveVersion: 1, Compatible: true}) {
		t.Fatalf("%+v %v", report, err)
	}
}

func TestStateCompatibilityRefusesWhatALoadRefuses(t *testing.T) {
	for name, contents := range map[string]string{
		"unknown version": strings.Replace(validStateJSON, `"version": 1`, `"version": 99`, 1),
		"repeated key":    strings.Replace(validStateJSON, `"version": 1,`, `"version": 1, "version": 1,`, 1),
		"unknown field":   strings.Replace(validStateJSON, `"version": 1,`, `"version": 1, "schema": 3,`, 1),
		"trailing data":   validStateJSON + "{}",
		"default route spelled out": strings.Replace(validStateJSON, `"name": "Office",`,
			`"name": "Office", "route": {"topology": "single_hop", "transport": "direct"},`, 1),
		"invalid profile": strings.Replace(validStateJSON, `"profile_0123456789abcdef",
      "name"`, `"profile_x",
      "name"`, 1),
	} {
		if _, err := inspectUnchanged(t, writeState(t, contents)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if _, _, err := loadState(writeState(t, contents)); err == nil {
			t.Fatalf("%s: the load accepted it", name)
		}
	}
}
