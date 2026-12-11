package transport

import "testing"

func TestArtifactPageSize(t *testing.T) {
	artifact := Artifact{MaxPageSize: 16 << 10}
	for size, want := range map[int]bool{
		4 << 10: true, 8 << 10: true, 16 << 10: true,
		64 << 10: false, 32 << 10: false, 12 << 10: false, 0: false, -(4 << 10): false,
	} {
		if got := artifact.supportsPageSize(size); got != want {
			t.Errorf("page %d: got %v", size, got)
		}
	}
	if (Artifact{}).supportsPageSize(4 << 10) {
		t.Error("an artifact without a page limit accepted a page")
	}
}
