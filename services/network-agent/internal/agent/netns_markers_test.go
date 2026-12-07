package agent

import (
	"testing"
	"time"
)

func TestMarkerSameRecord(t *testing.T) {
	id := netnsIdentity{Dev: 4, Ino: 9, NSID: 1, Token: "egresslab-" + "0123456789abcdef0123456789abcdef"}
	base := labMarker{Version: labMarkerVersion, Name: recOrphan, PID: 100, PIDStart: "7", CreatedAt: time.Unix(1, 0), Identity: &id}

	other := id
	other.Token = "egresslab-" + "fedcba9876543210fedcba9876543210"

	cases := map[string]func(*labMarker){
		"version":  func(m *labMarker) { m.Version = routeSocketMarkerVersion },
		"name":     func(m *labMarker) { m.Name = recActive },
		"pid":      func(m *labMarker) { m.PID = 101 },
		"start":    func(m *labMarker) { m.PIDStart = "8" },
		"created":  func(m *labMarker) { m.CreatedAt = m.CreatedAt.Add(time.Second) },
		"identity": func(m *labMarker) { m.Identity = &other },
		"none":     func(m *labMarker) { m.Identity = nil },
	}

	same := base
	same.Identity = &netnsIdentity{Dev: 4, Ino: 9, NSID: 1, Token: id.Token}
	if !base.sameRecord(same) {
		t.Fatal("an equal record differs")
	}

	for name, change := range cases {
		m := base
		change(&m)
		if base.sameRecord(m) || m.sameRecord(base) {
			t.Errorf("%s: a changed record reads the same", name)
		}
	}
}
