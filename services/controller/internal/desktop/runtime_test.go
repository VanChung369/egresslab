package desktop

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func TestObserverInspectsTrustedRuntimesOutsideOperations(t *testing.T) {
	f := newEngineFixture(t, "")
	gate := &sync.Mutex{}

	o := newRuntimeObserver(f.dataDir, gate, time.Now)

	var inspected []string
	o.inspect = func(ctx context.Context, rt control.TrustedRuntime) RuntimeObservation {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("inspection without a timeout")
		}
		inspected = append(inspected, rt.ID)
		return RuntimeObservation{ID: rt.ID, Status: "online"}
	}

	gate.Lock()
	o.observe(context.Background())
	gate.Unlock()

	if len(inspected) != 0 || o.Snapshot().ObservedAt != nil {
		t.Fatalf("observed during an operation: %v", inspected)
	}

	o.observe(context.Background())

	snapshot := o.Snapshot()
	if len(inspected) != 1 || inspected[0] != testRuntime || snapshot.ObservedAt == nil || snapshot.Runtimes[0].Status != "online" {
		t.Fatalf("inspected %v, snapshot %+v", inspected, snapshot)
	}
}
