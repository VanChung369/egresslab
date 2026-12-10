//go:build linux

package helperipc

import (
	"context"
	"testing"
)

func TestRouteGenerationChangeBeforeTheTrafficWindow(t *testing.T) {
	f, windows, preparation, lease := newRouteTrafficWindowFixture(t, true, unexpectedRouteTrafficMonitor(t))
	state := f.labs.tunnelStates.current()
	windows.generation = ipcGenerationB

	ran := false
	err := f.labs.WithPreparedTrafficWindow(context.Background(), lease.ReservationID, 1001,
		func(context.Context) error { ran = true; return nil })

	lab, _ := f.labs.labs.get(f.lab.ProfileID)
	if labCode(err) != CodeStateUncertain || ran || windows.opened != 0 || !state.candidateGenerationContradicted ||
		lab.State != LabFaulted || f.labs.tunnelStates.current().preparedLease != nil || windows.cleanups != 1 {
		t.Fatalf("Double-hop traffic on a changed generation: %v ran=%v opened=%d", err, ran, windows.opened)
	}

	requireNoRetirementProof(t, f, preparation)
}
