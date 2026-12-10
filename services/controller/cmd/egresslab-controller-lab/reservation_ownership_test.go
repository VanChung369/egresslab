//go:build windows || linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func journalBytes(t *testing.T, h *harness) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(h.dir, "egress-reservations.journal"))
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func TestReserveRefusedWhenUntrustWinsBeforeCommit(t *testing.T) {
	h := newHarness(t)
	h.mustRun("-approve", "init-reservations")
	rt := setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)
	before := journalBytes(t, h)
	h.runtimes[""] = &fakeRuntime{kind: "wsl", labs: map[string]string{}}

	var untrustErr error
	rt.onRecord = func(op string) {
		if op != control.LabReserveEgressCandidateOp {
			return
		}
		rt.onRecord = nil
		untrustErr = h.runAside("-approve", "untrust-runtime", runtimeA)
	}

	err := h.run("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	if untrustErr != nil {
		t.Fatalf("untrust before the commit: %v", untrustErr)
	}
	if labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted {
		t.Fatalf("reserve after untrust: %v", err)
	}
	if len(rt.candidateCalls) != 1 || len(rt.prepareCalls) != 0 {
		t.Fatalf("candidate calls %d, prepare calls %d", len(rt.candidateCalls), len(rt.prepareCalls))
	}
	if listed := reservationList(t, h); len(listed.Reservations) != 0 {
		t.Fatalf("hold committed for an untrusted runtime: %+v", listed.Reservations)
	}
	if !bytes.Equal(journalBytes(t, h), before) {
		t.Fatal("journal changed")
	}
}

func TestUntrustRefusedWhenReserveWins(t *testing.T) {
	h := newHarness(t)
	h.mustRun("-approve", "init-reservations")
	setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	held := reservationList(t, h).Reservations
	before := journalBytes(t, h)

	h.requireCode(labops.CodeRuntimeReservationHeld, "-approve", "untrust-runtime", runtimeA)

	state, err := control.LoadRuntimeState(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, trusted := state.RuntimeFor("wsl", "Ubuntu-A"); !trusted {
		t.Fatal("runtime untrusted")
	}
	if _, bound := state.Binding(h.profile.ID); !bound {
		t.Fatal("binding removed")
	}
	if after := reservationList(t, h).Reservations; len(after) != 1 || after[0].ID != held[0].ID {
		t.Fatalf("holds changed: %+v", after)
	}
	if !bytes.Equal(journalBytes(t, h), before) {
		t.Fatal("journal changed")
	}
}

func TestUntrustUnusedRuntimeRefusedForAnUnboundHold(t *testing.T) {
	h := newHarness(t)
	h.mustRun("-approve", "init-reservations")
	setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	if _, err := control.UpdateRuntimeState(h.dir, func(state *control.RuntimeState) error {
		state.RemoveBinding(h.profile.ID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	d := h.deps()
	session := &labops.Session{Deps: labops.Deps{OpenKeys: d.openKeys, Now: d.now, ReservationRoot: d.reservationRoot},
		DataDir: h.dir, Ctx: t.Context()}

	if _, err := session.UntrustUnusedRuntime(runtimeA); labruntime.ErrorCode(err) != labops.CodeRuntimeReservationHeld {
		t.Fatalf("untrust of a held runtime: %v", err)
	}

	state, err := control.LoadRuntimeState(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, trusted := state.RuntimeFor("wsl", "Ubuntu-A"); !trusted || len(reservationList(t, h).Reservations) != 1 {
		t.Fatal("runtime or hold changed")
	}
}

// A reservation holds the profile's binding lock through its commit: verify-lab cannot rewrite the
// binding meanwhile. A writer that skips the lock (an older controller) is still caught at the commit.
func TestReserveKeepsTheBindingUntilItCommits(t *testing.T) {
	h := newHarness(t)
	h.now = time.Now
	h.mustRun("-approve", "init-reservations")
	rt := setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)

	var verifyErr, rewriteErr error
	rt.onRecord = func(op string) {
		if op != control.LabReserveEgressCandidateOp {
			return
		}
		rt.onRecord = nil
		verifyErr = h.runAside("-approve", "-wsl-distro", "Ubuntu-A", "verify-lab", h.profile.ID, labNS)
		_, rewriteErr = control.UpdateRuntimeState(h.dir, func(state *control.RuntimeState) error {
			binding, _ := state.Binding(h.profile.ID)
			binding.UpdatedAt = binding.UpdatedAt.Add(time.Second)
			return state.SetBinding(binding)
		})
	}

	err := h.run("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	if labruntime.ErrorCode(verifyErr) != labruntime.CodeLabBusy || rewriteErr != nil ||
		labruntime.ErrorCode(err) != labruntime.CodeOwnershipMismatch {
		t.Fatalf("verify %v, rewrite %v, reserve %v", verifyErr, rewriteErr, err)
	}
	if len(reservationList(t, h).Reservations) != 0 {
		t.Fatal("hold committed")
	}
}

// cleanupHeadStart is how long a reservation keeps its binding lock after a lab cleanup asked for it:
// far past the lock's poll, so a cleanup that skipped the lock would act inside it.
const cleanupHeadStart = 300 * time.Millisecond

// A reservation takes the binding lock before it reads anything: while a lab cleanup holds it, the
// reservation is refused without a helper call or a journal change.
func TestReserveWaitsForTheBindingLock(t *testing.T) {
	h := newHarness(t)
	h.mustRun("-approve", "init-reservations")
	rt := setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)

	saved := longBindingWait
	longBindingWait = 100 * time.Millisecond
	t.Cleanup(func() { longBindingWait = saved })

	cleanup, err := control.LockProfileBinding(t.Context(), h.dir, h.profile.ID, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	before, calls := journalBytes(t, h), len(rt.calls)
	err = h.run("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	if labruntime.ErrorCode(err) != labruntime.CodeLabBusy || !bytes.Equal(journalBytes(t, h), before) ||
		slices.Contains(rt.calls[calls:], "ListLabs") || slices.Contains(rt.calls[calls:], control.LabReserveEgressCandidateOp) {
		t.Fatalf("reserve during a cleanup: %v, calls %v", err, rt.calls[calls:])
	}

	if err := cleanup.Close(); err != nil {
		t.Fatal(err)
	}

	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	if len(reservationList(t, h).Reservations) != 1 {
		t.Fatal("no hold once the cleanup ended")
	}
}

// A lab cleanup asked for during a reservation waits for its binding lock, then reads the journal and
// keeps the lab the new hold rides on.
func TestLabCleanupWaitsForAReservation(t *testing.T) {
	h := newHarness(t)
	h.now = time.Now
	h.mustRun("-approve", "init-reservations")
	rt := setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)

	s := &session{d: h.deps(), dataDir: h.dir, provider: rt}
	dropped := make(chan error, 1)

	rt.onRecord = func(op string) {
		if op != control.LabReserveEgressCandidateOp {
			return
		}
		rt.onRecord = nil
		go func() { dropped <- s.dropLeftover(context.Background(), h.profile.ID, labNS) }()
		time.Sleep(cleanupHeadStart)
	}

	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	err := <-dropped

	var stop *recoveryStop
	if !errors.As(err, &stop) || labruntime.ErrorCode(err) != labops.CodeReservationHeld || rt.labs[h.profile.ID] != labNS ||
		len(reservationList(t, h).Reservations) != 1 {
		t.Fatalf("cleanup during a reservation: %v, lab %q", err, rt.labs[h.profile.ID])
	}
}

type abandonResult struct {
	RuntimeID        string                      `json:"runtime_id"`
	State            string                      `json:"state"`
	UnboundProfiles  []string                    `json:"unbound_profiles"`
	KeptReservations []control.EgressReservation `json:"kept_reservations"`
}

func runAbandon(t *testing.T, h *harness, id string) abandonResult {
	t.Helper()

	h.mustRun("-approve", "abandon-runtime", id)

	var result abandonResult
	if err := json.Unmarshal(h.out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}

	return result
}

func TestAbandonRuntimeKeepsItsHolds(t *testing.T) {
	h := newHarness(t)
	h.now = time.Now
	h.mustRun("-approve", "init-reservations")
	rt := setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	held := reservationList(t, h).Reservations
	before := journalBytes(t, h)

	h.requireCode(labops.CodeRuntimeReservationHeld, "-approve", "untrust-runtime", runtimeA)
	rt.info.RuntimeID = runtimeB
	h.requireCode(labruntime.CodeRuntimeUntrusted, "-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")

	result := runAbandon(t, h, runtimeA)
	if result.RuntimeID != runtimeA || result.State != labops.RuntimeAbandoned ||
		len(result.UnboundProfiles) != 1 || result.UnboundProfiles[0] != h.profile.ID ||
		len(result.KeptReservations) != 1 || result.KeptReservations[0].ID != held[0].ID {
		t.Fatalf("abandon result: %+v", result)
	}
	if !bytes.Equal(journalBytes(t, h), before) {
		t.Fatal("journal changed")
	}
	if after := reservationList(t, h).Reservations; len(after) != 1 || after[0].ID != held[0].ID {
		t.Fatalf("holds after abandon: %+v", after)
	}
	if _, bound := h.binding(); bound {
		t.Fatal("binding kept")
	}

	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")
	state, err := control.LoadRuntimeState(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if trusted, ok := state.RuntimeFor("wsl", "Ubuntu-A"); !ok || trusted.ID != runtimeB {
		t.Fatalf("new runtime at the abandoned target: %+v", state.Runtimes)
	}
	h.requireCode(labruntime.CodeInvalidRequest, "-approve", "abandon-runtime", runtimeA)
}

func TestAbandonedRuntimeTrustedAgainReleasesItsHold(t *testing.T) {
	h, _, id := setupReleaseCLI(t)

	runAbandon(t, h, runtimeA)
	h.requireCode(labruntime.CodeRuntimeUntrusted, releaseCommand("Ubuntu-A", id)...)

	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")
	h.mustRun(releaseCommand("Ubuntu-A", id)...)
	if left := reservationList(t, h).Reservations; len(left) != 0 {
		t.Fatalf("holds after release: %+v", left)
	}
}

func TestAbandonRuntimeWithoutHolds(t *testing.T) {
	h := newHarness(t)
	h.mustRun("-approve", "init-reservations")
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")

	if result := runAbandon(t, h, runtimeA); len(result.KeptReservations) != 0 || len(result.UnboundProfiles) != 0 {
		t.Fatalf("abandon result: %+v", result)
	}
}

func TestReserveRefusedWhenAbandonWinsBeforeCommit(t *testing.T) {
	h := newHarness(t)
	h.mustRun("-approve", "init-reservations")
	rt := setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)
	before := journalBytes(t, h)
	h.runtimes[""] = &fakeRuntime{kind: "wsl", labs: map[string]string{}}

	var abandonErr error
	rt.onRecord = func(op string) {
		if op != control.LabReserveEgressCandidateOp {
			return
		}
		rt.onRecord = nil
		abandonErr = h.runAside("-approve", "abandon-runtime", runtimeA)
	}

	err := h.run("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	if abandonErr != nil || labruntime.ErrorCode(err) != labruntime.CodeRuntimeUntrusted {
		t.Fatalf("abandon %v, reserve %v", abandonErr, err)
	}
	if len(reservationList(t, h).Reservations) != 0 || !bytes.Equal(journalBytes(t, h), before) {
		t.Fatal("hold committed for an abandoned runtime")
	}
}
