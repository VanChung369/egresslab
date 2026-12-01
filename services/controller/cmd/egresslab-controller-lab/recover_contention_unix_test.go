//go:build linux || darwin

package main

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A journal another process holds is waited out before the lab is deleted, and the holds are read
// again once it is free.
func TestRecoveryLeftoverWaitsForTheJournal(t *testing.T) {
	shortContentionTimings(t)
	recoveryBusyWait = 5 * time.Second

	h := newHarness(t)
	h.now = time.Now
	h.mustRun("-approve", "init-reservations")

	rt := setupReservationLab(t, h, "Ubuntu-A", h.profile.ID)

	s := &session{d: h.deps(), dataDir: h.dir, provider: rt}

	authority, _, err := s.openReservationAuthority()
	if err != nil {
		t.Fatal(err)
	}

	journal, err := os.OpenFile(filepath.Join(h.dir, "egress-reservations.journal"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()

	fd := int(journal.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	const held = 200 * time.Millisecond

	unlocked := make(chan struct{})
	time.AfterFunc(held, func() {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		close(unlocked)
	})

	started := time.Now()
	err = s.dropLeftover(context.Background(), authority, h.profile.ID, labNS)
	<-unlocked

	if err != nil {
		t.Fatalf("a busy journal stopped the cleanup: %v", err)
	}

	if time.Since(started) < held {
		t.Fatal("the journal was not busy during the cleanup")
	}

	if _, exists := rt.labs[h.profile.ID]; exists {
		t.Fatal("the lab was not deleted")
	}
}
