package helperipc

import "testing"

func TestConnectionSlotsStreamsNeverTakeTheReserve(t *testing.T) {
	s := newConnectionSlots(4, 3, 2)

	for range 3 {
		if _, ok := s.tryStream(); !ok {
			t.Fatal("stream refused")
		}
	}

	if _, ok := s.tryStream(); ok {
		t.Fatal("a stream took the control reserve")
	}

	for range 2 {
		if _, ok := s.tryControl(); !ok {
			t.Fatal("control request refused beside full streams")
		}
	}

	if _, ok := s.tryControl(); ok {
		t.Fatal("more connections than both pools")
	}

	if len(s.general) != 3 || len(s.control) != 2 || len(s.pending) != 0 {
		t.Fatal("slots taken from the wrong pool")
	}
}

func TestConnectionSlotsControlPrefersTheReserve(t *testing.T) {
	s := newConnectionSlots(4, 3, 2)

	var releases []func()

	for range 2 {
		release, ok := s.tryControl()
		if !ok {
			t.Fatal("control request refused")
		}

		releases = append(releases, release)
	}

	if len(s.control) != 2 || len(s.general) != 0 {
		t.Fatal("control requests took general slots while the reserve had room")
	}

	// Once the reserve is full, control requests may use the general pool.
	release, ok := s.tryControl()
	if !ok || len(s.general) != 1 {
		t.Fatal("control request not admitted to the general pool")
	}

	releases = append(releases, release)

	for _, release := range releases {
		release()
		release()
	}

	if len(s.control) != 0 || len(s.general) != 0 {
		t.Fatal("a release freed the wrong slot, or twice")
	}
}

func TestConnectionSlotsPendingIsSeparate(t *testing.T) {
	s := newConnectionSlots(2, 1, 1)

	first, ok := s.tryPending()
	if !ok {
		t.Fatal("pending refused")
	}

	if _, ok := s.tryPending(); !ok {
		t.Fatal("second pending refused")
	}

	if _, ok := s.tryPending(); ok {
		t.Fatal("pending beyond its pool")
	}

	if _, ok := s.tryStream(); !ok {
		t.Fatal("pending connections took a stream's slot")
	}

	if _, ok := s.tryControl(); !ok {
		t.Fatal("pending connections took the reserve")
	}

	first()
	first()

	if len(s.pending) != 1 {
		t.Fatal("a pending release freed twice")
	}
}
