package helperipc

import (
	"errors"
	"fmt"
	"testing"
)

func TestConfiguredTunnelLifecycle(t *testing.T) {
	backend := &multiProfileTestBackend{byNamespace: make(map[string]*fakeTrafficWindowBackend)}

	for _, slots := range []int{1, 2, 4, 8} {
		l, err := NewGenerationProbeLifecycleWithSlots(&fakeLifecycleBackend{}, backend, slots)
		if err != nil {
			t.Fatal(err)
		}

		if l.tunnelStates.slotLimit() != slots || l.generationProbes == nil || l.multiProbes == nil {
			t.Fatalf("incorrect lifecycle for %d slots", slots)
		}
	}

	for _, slots := range []int{-1, 0, 3, 5, 9} {
		l, err := NewGenerationProbeLifecycleWithSlots(&fakeLifecycleBackend{}, backend, slots)
		if err == nil || l != nil {
			t.Fatal("invalid lifecycle created")
		}
	}

	l := NewGenerationProbeLifecycle(&fakeLifecycleBackend{}, backend)

	if l.tunnelStates.slotLimit() != 1 {
		t.Fatal("default slot limit changed")
	}
}

func TestTunnelRegistryConfiguredCapacity(t *testing.T) {
	for _, slots := range []int{1, 2, 4, 8} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			r := &profileTunnelRegistry{maxSlots: slots}

			lab := func(i int) LabInfo {
				return LabInfo{
					ProfileID: fmt.Sprintf("profile_%016x", i),
					Namespace: fmt.Sprintf("egresslab-lab-%016x", i),
					State:     LabSealed,
				}
			}

			states := make([]*profileTunnelState, slots)

			for i := range slots {
				state, err := r.claimLocked(lab(i + 1))
				if err != nil {
					t.Fatal(err)
				}

				states[i] = state
			}

			full := r.published.Load()

			if full == nil || len(full.byProfile) != slots {
				t.Fatal("incorrect published membership")
			}

			if _, err := r.claimLocked(lab(slots + 1)); !errors.Is(err, errTunnelSlotBusy) {
				t.Fatalf("slot limit exceeded: %v", err)
			}

			if err := r.validateLocked(); err != nil {
				t.Fatal(err)
			}

			if err := r.retireLocked(lab(1), states[0]); err != nil {
				t.Fatal(err)
			}

			replacement, err := r.claimLocked(lab(slots + 1))
			if err != nil {
				t.Fatal(err)
			}

			if replacement == states[0] {
				t.Fatal("retired state reused")
			}

			for i := 1; i < slots; i++ {
				if r.lookupPublished(lab(i+1).ProfileID) != states[i] {
					t.Fatal("unrelated profile changed")
				}
			}

			if len(full.byProfile) != slots || full.byProfile[lab(1).ProfileID] != states[0] {
				t.Fatal("previous snapshot was modified")
			}

			if err := r.validateLocked(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
