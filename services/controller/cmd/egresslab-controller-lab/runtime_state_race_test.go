package main

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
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

func shortBindingWait(t *testing.T) {
	t.Helper()

	short, long := bindingWait, longBindingWait
	bindingWait, longBindingWait = 100*time.Millisecond, 100*time.Millisecond

	t.Cleanup(func() { bindingWait, longBindingWait = short, long })
}

func countCalls(calls []string, op string) int {
	n := 0
	for _, call := range calls {
		if call == op {
			n++
		}
	}

	return n
}

// create-lab holds the profile's binding lock from its first update to its record. An unbind-profile
// meanwhile used to remove the binding and be undone by the record; another create-lab, here or on
// another runtime, could bind the profile twice; a verify-lab or delete-lab could leave a stale
// record. All now get LAB_BUSY.
func TestCreateLabHoldsTheProfileBinding(t *testing.T) {
	for name, args := range map[string][]string{
		"unbind-profile":        {"-approve", "-wsl-distro", "Ubuntu-A", "unbind-profile"},
		"create-lab":            {"-approve", "-wsl-distro", "Ubuntu-A", "create-lab"},
		"create-lab on another": {"-approve", "-wsl-distro", "Ubuntu-B", "create-lab"},
		"verify-lab":            {"-wsl-distro", "Ubuntu-A", "verify-lab"},
		"delete-lab":            {"-approve", "-wsl-distro", "Ubuntu-A", "delete-lab"},
	} {
		t.Run(name, func(t *testing.T) {
			shortBindingWait(t)

			h := newHarness(t)
			a := h.runtimes["Ubuntu-A"]
			h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")
			h.mustRun("-approve", "-wsl-distro", "Ubuntu-B", "trust-runtime")

			args = append(slices.Clone(args), h.profile.ID)
			if name == "verify-lab" || name == "delete-lab" {
				args = append(args, labNS)
			}

			// Between create-lab's first update and the helper's answer.
			var meanwhile error

			a.onRecord = func(op string) {
				if op != "CreateLab" {
					return
				}

				a.onRecord = nil
				meanwhile = h.run(args...)
			}

			h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "create-lab", h.profile.ID)

			if labruntime.ErrorCode(meanwhile) != labruntime.CodeLabBusy {
				t.Fatalf("%s during create-lab: %v", name, meanwhile)
			}

			if b, ok := h.binding(); !ok || b.RuntimeID != runtimeA || b.Namespace != labNS || b.HelperEpoch != epoch1 {
				t.Fatalf("binding after create-lab: %+v %v", b, ok)
			}

			b := h.runtimes["Ubuntu-B"]
			if countCalls(a.calls, "CreateLab")+countCalls(b.calls, "CreateLab") != 1 || countCalls(a.calls, "DeleteLab") != 0 {
				t.Fatalf("helper calls: %v", a.calls)
			}

			// Released with the command: the usual order works again.
			h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "delete-lab", h.profile.ID, labNS)
			h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "unbind-profile", h.profile.ID)

			if _, ok := h.binding(); ok {
				t.Fatal("binding kept after unbind")
			}
		})
	}
}

// The other way round: unbind-profile and verify-lab hold the lock across their helper call too.
// A delete-lab between verify-lab's helper answer and its record used to leave the deleted lab's
// record behind.
func TestBindingHoldersRefuseOthers(t *testing.T) {
	t.Run("create-lab during unbind-profile", func(t *testing.T) {
		shortBindingWait(t)

		h := newHarness(t)
		a := h.runtimes["Ubuntu-A"]
		h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")
		h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "create-lab", h.profile.ID)
		h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "delete-lab", h.profile.ID, labNS)

		var meanwhile error

		a.onListLabs = func(int) {
			a.onListLabs = nil
			meanwhile = h.run("-approve", "-wsl-distro", "Ubuntu-A", "create-lab", h.profile.ID)
		}

		h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "unbind-profile", h.profile.ID)

		if labruntime.ErrorCode(meanwhile) != labruntime.CodeLabBusy || countCalls(a.calls, "CreateLab") != 1 {
			t.Fatalf("create-lab during unbind-profile: %v", meanwhile)
		}

		if _, ok := h.binding(); ok {
			t.Fatal("the unbind was undone")
		}
	})

	for _, command := range []string{"unbind-profile", "delete-lab"} {
		t.Run(command+" during verify-lab", func(t *testing.T) {
			shortBindingWait(t)

			h := newHarness(t)
			a := h.runtimes["Ubuntu-A"]
			h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")
			h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "create-lab", h.profile.ID)

			args := []string{"-approve", "-wsl-distro", "Ubuntu-A", command, h.profile.ID}
			if command == "delete-lab" {
				args = append(args, labNS)
			}

			var meanwhile error

			a.onRecord = func(op string) {
				if op != "VerifyLab" {
					return
				}

				a.onRecord = nil
				meanwhile = h.run(args...)
			}

			h.mustRun("-wsl-distro", "Ubuntu-A", "verify-lab", h.profile.ID, labNS)

			if labruntime.ErrorCode(meanwhile) != labruntime.CodeLabBusy || countCalls(a.calls, "DeleteLab") != 0 {
				t.Fatalf("%s during verify-lab: %v", command, meanwhile)
			}

			if b, ok := h.binding(); !ok || b.Namespace != labNS {
				t.Fatalf("binding after verify-lab: %+v %v", b, ok)
			}
		})
	}
}

// A recovery attempt holds the binding lock from before its preflight: an unbind-profile during the
// attempt is refused, and one before it stops the recovery at the preflight.
func TestServeEndpointRecoveryHoldsTheBinding(t *testing.T) {
	t.Run("unbind-profile during the attempt", func(t *testing.T) {
		shortRecoveryTimings(t)
		shortBindingWait(t)

		e := newEndpointHarness(t)
		e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

		var meanwhile error

		start := e.rt.listCalls
		e.rt.onListLabs = func(call int) {
			if call != start+2 {
				return
			}

			e.rt.fault(e.profile.ID)

			// The faulted lab is gone; the attempt's preflight asks the helper.
			e.rt.onRecord = func(op string) {
				if op != "DeleteLab" {
					return
				}

				e.rt.onRecord = nil

				e.rt.mu.Lock()
				e.rt.onHelperInfo = func(int) {
					e.rt.onHelperInfo = nil
					meanwhile = e.runAside("-approve", "-wsl-distro", "Ubuntu-A", "unbind-profile", e.profile.ID)
				}
				e.rt.mu.Unlock()
			}
		}

		running := e.serve(t)
		waitForNewHold(t, e.harness, running.ReservationID)

		if err := running.stop(); err != nil {
			t.Fatal(err)
		}

		if labruntime.ErrorCode(meanwhile) != labruntime.CodeLabBusy {
			t.Fatalf("unbind-profile during the attempt: %v", meanwhile)
		}

		if b, ok := e.binding(); !ok || b.RuntimeID != runtimeA {
			t.Fatalf("binding after the recovery: %+v %v", b, ok)
		}
	})

	t.Run("unbind-profile before the attempt", func(t *testing.T) {
		shortRecoveryTimings(t)

		e := newEndpointHarness(t)
		e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

		start := e.rt.listCalls
		e.rt.onListLabs = func(call int) {
			if call != start+2 {
				return
			}

			e.rt.fault(e.profile.ID)

			// Right after the faulted lab is gone, before the attempt takes the lock.
			e.rt.onRecord = func(op string) {
				if op != "DeleteLab" {
					return
				}

				e.rt.onRecord = nil

				e.rt.mu.Lock()
				e.rt.onHelperInfo = nil
				e.rt.mu.Unlock()

				if _, err := control.UpdateRuntimeState(e.dir, func(s *control.RuntimeState) error {
					s.RemoveBinding(e.profile.ID)
					return nil
				}); err != nil {
					t.Error(err)
				}
			}
		}

		running := e.serve(t)

		if err := waitForEnd(t, running); err == nil || !strings.Contains(err.Error(), "no runtime binding") {
			t.Fatalf("endpoint ended with %v", err)
		}

		if _, ok := e.binding(); ok || countCalls(e.rt.calls, "CreateLab") != 1 {
			t.Fatalf("the recovery bound the profile again: %v", e.rt.calls)
		}
	})

	t.Run("binding removed without the lock", func(t *testing.T) {
		shortRecoveryTimings(t)

		e := newEndpointHarness(t)
		e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 3}

		start := e.rt.listCalls
		e.rt.onListLabs = func(call int) {
			if call != start+2 {
				return
			}

			e.rt.fault(e.profile.ID)

			// After the attempt's preflight read the binding: an untrust-runtime and a new trust, or
			// an older controller, take no binding lock.
			e.rt.onRecord = func(op string) {
				if op != "DeleteLab" {
					return
				}

				e.rt.onRecord = nil

				e.rt.mu.Lock()
				e.rt.onHelperInfo = func(int) {
					e.rt.onHelperInfo = nil

					if _, err := control.UpdateRuntimeState(e.dir, func(s *control.RuntimeState) error {
						s.RemoveBinding(e.profile.ID)
						return nil
					}); err != nil {
						t.Error(err)
					}
				}
				e.rt.mu.Unlock()
			}
		}

		running := e.serve(t)

		if err := waitForEnd(t, running); labruntime.ErrorCode(err) != labruntime.CodeOwnershipMismatch ||
			!strings.Contains(err.Error(), "no longer bound") {
			t.Fatalf("endpoint ended with %v", err)
		}

		if _, ok := e.binding(); ok || countCalls(e.rt.calls, "CreateLab") != 1 {
			t.Fatalf("the recovery bound the profile again: %v", e.rt.calls)
		}
	})
}

// A recovery attempt waits through another holder of the binding lock instead of spending an attempt
// on LAB_BUSY, and creates its lab only once the holder let go. The holder takes the lock between
// two attempts: the faulted lab's delete-lab, which also waits, is already done then.
func TestServeEndpointRecoveryWaitsForTheBindingLock(t *testing.T) {
	shortRecoveryTimings(t)
	shortBindingWait(t)
	longBindingWait = 10 * time.Second
	recoveryBackoff = 500 * time.Millisecond

	e := newEndpointHarness(t)
	e.policy = recoveryPolicy{enabled: true, sameIP: true, attempts: 2}

	var held, released atomic.Bool

	start := e.rt.listCalls
	e.rt.onListLabs = func(call int) {
		if call != start+2 {
			return
		}

		e.rt.fault(e.profile.ID)

		// The first attempt's tunnel fails and its lab is dropped; while the recovery backs off,
		// another process takes the binding lock for a second.
		connects := 0

		e.rt.onRecord = func(op string) {
			switch op {
			case "ConnectTunnel":
				connects++

				e.rt.tunnelErr = nil
				if connects == 1 {
					e.rt.tunnelErr = labruntime.Errorf(labruntime.CodeStageNotFound, "stage replaced")
				}

			case "DeleteLab":
				if connects != 1 || held.Load() {
					return
				}

				held.Store(true)

				go func() {
					holder, err := control.LockProfileBinding(context.Background(), e.dir, e.profile.ID, 5*time.Second)
					if err != nil {
						t.Error(err)
						return
					}

					time.Sleep(time.Second)
					released.Store(true)
					_ = holder.Close()
				}()

			case "CreateLab":
				if held.Load() && !released.Load() {
					t.Error("the recovery created its lab while another process held the binding lock")
				}
			}
		}
	}

	running := e.serve(t)
	hold := waitForNewHold(t, e.harness, running.ReservationID)

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	if hold.ID == running.ReservationID || countCalls(e.rt.calls, "CreateLab") != 3 || !released.Load() {
		t.Fatalf("recovery did not wait for the lock: %v", e.rt.calls)
	}
}
