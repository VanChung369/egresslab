package wstunnel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

var releaseManifest = filepath.Join("..", "..", "..", "..", "..", "third_party", "wstunnel", "release.json")

func TestArtifactsMatchTheReleaseManifest(t *testing.T) {
	data, err := os.ReadFile(releaseManifest)
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Version   string
		Artifacts map[string]struct {
			ExecutableSHA256 string `json:"executable_sha256"`
		}
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}

	if manifest.Version != pinnedVersion || len(manifest.Artifacts) != len(artifacts) {
		t.Fatalf("manifest %s with %d artifacts, pinned %s with %d", manifest.Version, len(manifest.Artifacts),
			pinnedVersion, len(artifacts))
	}
	for arch, artifact := range artifacts {
		if entry, ok := manifest.Artifacts["linux_"+arch]; !ok || entry.ExecutableSHA256 != artifact.Digest {
			t.Errorf("%s: manifest %q, pinned %q", arch, entry.ExecutableSHA256, artifact.Digest)
		}
	}
}

func TestArtifactPerArchitecture(t *testing.T) {
	for arch, page := range map[string]int{"amd64": 4 << 10, "arm64": 16 << 10} {
		if artifact, ok := (Adapter{}).Artifact(arch); !ok || artifact.MaxPageSize != page || len(artifact.Digest) != 64 {
			t.Errorf("%s: %+v %v", arch, artifact, ok)
		}
	}
	if _, ok := (Adapter{}).Artifact("riscv64"); ok {
		t.Error("an unbuilt architecture has an artifact")
	}
}
