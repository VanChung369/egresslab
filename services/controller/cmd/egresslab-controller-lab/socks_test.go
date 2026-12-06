package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func TestServeSocksArguments(t *testing.T) {
	h := newHarness(t)
	id := "reservation_0123456789abcdef0123456789abcdef"

	if err := h.run("serve-socks", id, "1080"); err == nil || !strings.Contains(err.Error(), "requires -approve") {
		t.Fatal("an unapproved proxy accepted")
	}

	for _, args := range [][]string{
		{"-approve", "serve-socks"},
		{"-approve", "serve-socks", id},
		{"-approve", "serve-socks", "reservation_1", "1080"},
		{"-approve", "serve-socks", id, "80"},
		{"-approve", "serve-socks", id, "0"},
		{"-approve", "serve-socks", id, "65536"},
		{"-approve", "serve-socks", id, "01080"},
		{"-approve", "serve-socks", id, "1080", "extra"},
	} {
		if err := h.run(args...); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Fatalf("invalid arguments accepted: %v: %v", args, err)
		}
	}

	if h.reached != 0 {
		t.Fatal("invalid arguments reached a runtime")
	}
}

// The next CONNECT is refused before its capability is sent, and a new listener does not start.
func TestServeSocksRefusesADeletedProfile(t *testing.T) {
	e := newEndpointHarness(t)
	if err := e.store.DeleteEndpoint(e.endpoint.ID); err != nil {
		t.Fatal(err)
	}

	holds := heldReservations(t, e.harness)
	if len(holds) != 1 {
		t.Fatalf("%d holds", len(holds))
	}

	serveSocks := func(s *session) error {
		s.provider = e.rt
		return s.serveSocks(holds[0].ID, strconv.Itoa(freeLoopbackPort(t)))
	}

	running := e.serveWith(t, serveSocks)

	if code := running.connect(t); code != 1 {
		t.Fatalf("first CONNECT answered %d", code)
	}

	if err := e.store.DeleteProfile(e.profile.ID); err != nil {
		t.Fatal(err)
	}

	if code := running.connect(t); code != 2 {
		t.Fatalf("CONNECT after the delete answered %d", code)
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	if len(e.rt.streamCalls) != 1 {
		t.Fatalf("%d streams opened", len(e.rt.streamCalls))
	}

	// Ended already: a listener that starts returns at once.
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	err := serveSocks(&session{d: e.deps(), dataDir: e.dir, ctx: ended})
	if err == nil || !strings.Contains(err.Error(), "profile not found") {
		t.Fatalf("a listener started for a deleted profile: %v", err)
	}
}

// A route edited into state.json while the listener runs: the next CONNECT is refused, and a new
// listener does not start.
func TestServeSocksRefusesAnUnsupportedRoute(t *testing.T) {
	e := newEndpointHarness(t)
	if err := e.store.DeleteEndpoint(e.endpoint.ID); err != nil {
		t.Fatal(err)
	}

	holds := heldReservations(t, e.harness)
	if len(holds) != 1 {
		t.Fatalf("%d holds", len(holds))
	}

	serveSocks := func(s *session) error {
		s.provider = e.rt
		return s.serveSocks(holds[0].ID, strconv.Itoa(freeLoopbackPort(t)))
	}

	running := e.serveWith(t, serveSocks)

	if code := running.connect(t); code != 1 {
		t.Fatalf("first CONNECT answered %d", code)
	}

	path := filepath.Join(e.dir, "state.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}

	state["version"] = 2
	for _, p := range state["profiles"].([]any) {
		if profile := p.(map[string]any); profile["id"] == e.profile.ID {
			profile["route"] = map[string]any{"topology": "double_hop", "transport": "direct"}
		}
	}

	if data, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if code := running.connect(t); code != 2 {
		t.Fatalf("CONNECT after the edit answered %d", code)
	}

	if err := running.stop(); err != nil {
		t.Fatal(err)
	}

	if len(e.rt.streamCalls) != 1 {
		t.Fatalf("%d streams opened", len(e.rt.streamCalls))
	}

	ended, cancel := context.WithCancel(context.Background())
	cancel()

	if err := serveSocks(&session{d: e.deps(), dataDir: e.dir, ctx: ended}); labruntime.ErrorCode(err) != labops.CodeRouteUnsupported {
		t.Fatalf("a listener started for a double-hop profile: %v", err)
	}
}
