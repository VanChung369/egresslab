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

	// The route refresh runs after the runtimes, under the same gate.
	refreshed := 0
	o.after = func(_ context.Context, runtimes RuntimeSnapshot) {
		if len(runtimes.Runtimes) != 1 || runtimes.Runtimes[0].Status != "online" {
			t.Errorf("refresh given %+v", runtimes)
		}
		if gate.TryLock() {
			gate.Unlock()
			t.Error("route refresh outside the gate")
		}
		if len(inspected) != 1 {
			t.Error("route refresh before the runtimes")
		}
		refreshed++
	}

	gate.Lock()
	o.observe(context.Background())
	gate.Unlock()

	if len(inspected) != 0 || refreshed != 0 || o.Snapshot().ObservedAt != nil {
		t.Fatalf("observed during an operation: %v", inspected)
	}

	o.observe(context.Background())

	if refreshed != 1 {
		t.Fatalf("routes refreshed %d times", refreshed)
	}

	snapshot := o.Snapshot()
	if len(inspected) != 1 || inspected[0] != testRuntime || snapshot.ObservedAt == nil || snapshot.Runtimes[0].Status != "online" {
		t.Fatalf("inspected %v, snapshot %+v", inspected, snapshot)
	}
}

func TestHelperStatus(t *testing.T) {
	rt := control.TrustedRuntime{ID: testRuntime, PublicKeySHA256: testKey}
	current := control.LabHelperInfo{AuthorizationConfigured: true, HelperID: testHelper, PublicKeySHA256: testKey,
		RuntimeID: testRuntime, Interface: control.LabHelperInterface}

	older, newer, other := current, current, current
	older.Interface--
	newer.Interface++
	other.PublicKeySHA256 = "cd" + testKey[2:]

	for want, info := range map[string]control.LabHelperInfo{"online": current, "incompatible": older, "untrusted": other} {
		if got := helperStatus(rt, info); got != want {
			t.Errorf("%s: %s", want, got)
		}
	}

	if got := helperStatus(rt, newer); got != "online" {
		t.Errorf("newer helper: %s", got)
	}
}

func TestObservationConfigImport(t *testing.T) {
	rt := control.TrustedRuntime{ID: testRuntime, PublicKeySHA256: testKey}
	info := control.LabHelperInfo{AuthorizationConfigured: true, HelperID: testHelper, PublicKeySHA256: testKey,
		RuntimeID: testRuntime, Interface: control.LabHelperInterface}

	staging := info
	staging.Interface = control.LabStageConfigInterface
	foreign := staging
	foreign.PublicKeySHA256 = "cd" + testKey[2:]

	for name, c := range map[string]struct {
		info   control.LabHelperInfo
		status string
		epoch  string
		staged bool
	}{
		"oldest helper":    {info, RuntimeOnline, testHelper, false},
		"staging helper":   {staging, RuntimeOnline, testHelper, true},
		"untrusted helper": {foreign, RuntimeUntrusted, "", false},
	} {
		got := RuntimeObservation{ID: testRuntime}.withHelper(rt, c.info)
		if got.Status != c.status || got.HelperEpoch != c.epoch || got.ConfigImport != c.staged {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
