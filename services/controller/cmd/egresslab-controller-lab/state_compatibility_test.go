package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func dataFiles(t *testing.T, dir string) map[string]string {
	t.Helper()

	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return files
}

func TestInspectStateCompatibilityStaysLocal(t *testing.T) {
	h := newHarness(t)
	before := dataFiles(t, h.dir)

	h.mustRun("inspect-state-compatibility")

	var report control.StateCompatibility
	if err := json.Unmarshal(h.out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	want := control.StateCompatibility{Exists: true, StoredVersion: 1, EffectiveVersion: 1, Profiles: 1, Compatible: true}
	if report != want {
		t.Fatalf("report %+v", report)
	}
	if h.reached != 0 || !maps.Equal(before, dataFiles(t, h.dir)) {
		t.Fatal("the inspection reached a runtime or changed the data directory")
	}

	if err := h.run("inspect-state-compatibility", "extra"); err == nil {
		t.Fatal("an extra argument was accepted")
	}
}
