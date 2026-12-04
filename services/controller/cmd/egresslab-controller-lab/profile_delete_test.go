package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func profileDeleter(t *testing.T, h *harness, store *control.Store) func(context.Context, string) error {
	t.Helper()

	d := h.deps()

	return labops.ProfileDeleter(labops.Deps{OpenKeys: d.openKeys, Now: time.Now, ReservationRoot: d.reservationRoot},
		h.dir, store.DeleteProfile)
}

func requireRefusal(t *testing.T, err error, code string) {
	t.Helper()

	var refusal *control.ProfileRefusal
	if !errors.As(err, &refusal) || refusal.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}

func TestDeleteProfileWaitsForTheRouteToBeGone(t *testing.T) {
	h := newHarness(t)
	h.now = time.Now

	h.mustRun("-approve", "init-reservations")
	setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)

	store, err := control.NewStore(filepath.Join(h.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	deleteProfile := profileDeleter(t, h, store)

	requireRefusal(t, deleteProfile(context.Background(), h.profile.ID), labops.CodeProfileBound)

	// A binding lost by other means: the journal still names the profile.
	binding, _ := h.binding()

	if _, err := control.UpdateRuntimeState(h.dir, func(s *control.RuntimeState) error {
		s.RemoveBinding(h.profile.ID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	requireRefusal(t, deleteProfile(context.Background(), h.profile.ID), labops.CodeReservationHeld)

	if _, err := control.UpdateRuntimeState(h.dir, func(s *control.RuntimeState) error { return s.SetBinding(binding) }); err != nil {
		t.Fatal(err)
	}

	holds := reservationList(t, h).Reservations
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "release-egress", holds[0].ID)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "delete-lab", h.profile.ID, labNS)
	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "unbind-profile", h.profile.ID)

	if err := deleteProfile(context.Background(), h.profile.ID); err != nil || len(store.Profiles()) != 0 {
		t.Fatalf("delete: %v", err)
	}
}

func TestCreateLabReadsTheProfileUnderTheBindingLock(t *testing.T) {
	h := newHarness(t)

	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "trust-runtime")

	lock, err := control.LockProfileBinding(context.Background(), h.dir, h.profile.ID, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	created := make(chan error, 1)

	go func() { created <- h.runAside("-approve", "-wsl-distro", "Ubuntu-A", "create-lab", h.profile.ID) }()

	time.Sleep(200 * time.Millisecond)

	store, err := control.NewStore(filepath.Join(h.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	if err := store.DeleteProfile(h.profile.ID); err != nil {
		t.Fatal(err)
	}

	_ = lock.Close()

	if err := <-created; err == nil || labruntime.ErrorCode(err) == labruntime.CodeLabBusy {
		t.Fatalf("create-lab of a deleted profile: %v", err)
	}

	if _, bound := h.binding(); bound {
		t.Fatal("a deleted profile was bound")
	}
}
