package main

import (
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// An untrust-runtime while create-lab waits for the helper is not undone by create-lab's record.
func TestCreateLabKeepsAnUntrustMeanwhile(t *testing.T) {
	h := newHarness(t)
	a := h.runtimes["Ubuntu-A"]
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")

	a.afterChange = func() {
		if _, err := control.UpdateRuntimeState(h.dir, func(s *control.RuntimeState) error { return s.Untrust(runtimeA) }); err != nil {
			t.Error(err)
		}
	}

	err := h.run("-approve", "-wsl-distro", "Ubuntu-A", "create-lab", h.profile.ID)
	if labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted || !strings.Contains(err.Error(), "record was not saved") {
		t.Fatalf("create-lab: %v", err)
	}

	state, err := control.LoadRuntimeState(h.dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(state.Runtimes) != 0 || len(state.Bindings) != 0 {
		t.Fatalf("the untrust was undone: %+v", state)
	}
}

// A newer lab's record, written while delete-lab or verify-lab waits for the helper (after a helper
// restart and a new create-lab, say), is neither cleared nor overwritten.
func TestLateLabCommandsKeepANewerRecord(t *testing.T) {
	const newer = "egresslab-lab-fedcba9876543210"

	for _, op := range []string{"delete-lab", "verify-lab"} {
		t.Run(op, func(t *testing.T) {
			h := newHarness(t)
			a := h.runtimes["Ubuntu-A"]
			h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")
			h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "create-lab", h.profile.ID)

			helperOp := map[string]string{"delete-lab": "DeleteLab", "verify-lab": "VerifyLab"}[op]

			a.onRecord = func(recorded string) {
				if recorded != helperOp {
					return
				}

				_, err := control.UpdateRuntimeState(h.dir, func(s *control.RuntimeState) error {
					return s.SetBinding(control.RuntimeBinding{ProfileID: h.profile.ID, RuntimeID: runtimeA, Namespace: newer,
						HelperEpoch: epoch2, UpdatedAt: time.Unix(1795500100, 0).UTC()})
				})
				if err != nil {
					t.Error(err)
				}
			}

			err := h.run("-approve", "-wsl-distro", "Ubuntu-A", op, h.profile.ID, labNS)

			switch op {
			case "delete-lab":
				if err != nil {
					t.Fatalf("delete-lab: %v", err)
				}
			case "verify-lab":
				if labruntime.ErrorCode(err) != labruntime.CodeOwnershipMismatch {
					t.Fatalf("verify-lab: %v", err)
				}
			}

			if b, _ := h.binding(); b.Namespace != newer || b.HelperEpoch != epoch2 {
				t.Fatalf("the newer record was lost: %+v", b)
			}
		})
	}
}

// Another process's binding, written while create-lab or delete-lab waits for the helper (a second
// endpoint recovering on another runtime, say), survives both.
func TestLabRecordsKeepOtherWritersChanges(t *testing.T) {
	h := newHarness(t)
	a := h.runtimes["Ubuntu-A"]
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-B", "trust-runtime")

	bindMeanwhile := func(profileID, runtimeID string) func() {
		return func() {
			_, err := control.UpdateRuntimeState(h.dir, func(s *control.RuntimeState) error {
				return s.SetBinding(control.RuntimeBinding{ProfileID: profileID, RuntimeID: runtimeID,
					UpdatedAt: time.Unix(1795500000, 0).UTC()})
			})
			if err != nil {
				t.Error(err)
			}
		}
	}

	a.afterChange = bindMeanwhile("profile_00000000000000bb", runtimeB)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "create-lab", h.profile.ID)

	a.afterChange = bindMeanwhile("profile_00000000000000cc", runtimeA)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "delete-lab", h.profile.ID, labNS)

	state, err := control.LoadRuntimeState(h.dir)
	if err != nil {
		t.Fatal(err)
	}

	own, _ := state.Binding(h.profile.ID)
	_, second := state.Binding("profile_00000000000000bb")
	_, third := state.Binding("profile_00000000000000cc")

	if !second || !third || own.RuntimeID != runtimeA || own.Namespace != "" || len(state.Bindings) != 3 {
		t.Fatalf("bindings after concurrent writers: %+v", state.Bindings)
	}
}
