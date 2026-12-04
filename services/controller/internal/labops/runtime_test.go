package labops

import (
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func TestUntrustUnusedRuntime(t *testing.T) {
	session, _, profileID := stageSession(t)
	bindForStage(t, session.DataDir, control.RuntimeBinding{ProfileID: profileID, RuntimeID: stageRuntime,
		UpdatedAt: time.Now().UTC()})

	if _, err := session.UntrustUnusedRuntime(stageRuntime); labruntime.ErrorCode(err) != CodeRuntimeInUse {
		t.Fatalf("bound runtime: %v", err)
	}

	if _, err := session.UntrustUnusedRuntime("runtime_00000000000000000000000000000009"); labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted {
		t.Fatalf("unknown runtime: %v", err)
	}

	state, err := session.UntrustUnusedRuntime(otherStageRuntime)
	if err != nil {
		t.Fatal(err)
	}

	stored, err := control.LoadRuntimeState(session.DataDir)
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range []*control.RuntimeState{state, stored} {
		if len(s.Runtimes) != 1 || s.Runtimes[0].ID != stageRuntime || len(s.Bindings) != 1 {
			t.Fatalf("after untrust: %+v", s)
		}
	}
}
