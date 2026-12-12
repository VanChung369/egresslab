//go:build linux

package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRouteTrafficRefusesIncompleteProvisioning(t *testing.T) {
	for _, tt := range []struct{ validate, proxy bool }{{false, false}, {true, false}, {false, true}} {
		err := run(1000, 1000, "/nonexistent/key", true, true, true, false, 2000, 2000, true,
			proxyFlags{enable: tt.proxy, uid: 3000, gid: 3000}, 2, tt.validate, true, noRelay, activationExpectation{})
		if err == nil || !strings.Contains(err.Error(), "route traffic requires") {
			t.Fatalf("validate=%v proxy=%v: %v", tt.validate, tt.proxy, err)
		}
	}
}

func TestRouteValidationFlags(t *testing.T) {
	type settings struct {
		slots     int
		key       string
		lifecycle bool
		vault     bool
		tunnel    bool
		single    bool
		multi     bool
		proxy     bool
	}
	full := settings{slots: 2, key: "/test/key", lifecycle: true, vault: true, tunnel: true, multi: true, proxy: true}
	for name, mutate := range map[string]func(*settings){
		"one slot":       func(s *settings) { s.slots = 1 },
		"invalid slots":  func(s *settings) { s.slots = 3 },
		"missing key":    func(s *settings) { s.key = "" },
		"no lifecycle":   func(s *settings) { s.lifecycle = false },
		"no vault":       func(s *settings) { s.vault = false },
		"no tunnel":      func(s *settings) { s.tunnel = false },
		"legacy probe":   func(s *settings) { s.single = true },
		"no multi probe": func(s *settings) { s.multi = false },
		"no proxy setup": func(s *settings) { s.proxy = false },
	} {
		t.Run(name, func(t *testing.T) {
			s := full
			mutate(&s)
			if err := validateRouteValidationFlags(true, s.slots, s.key, s.lifecycle, s.vault, s.tunnel,
				s.single, s.multi, s.proxy); err == nil {
				t.Fatal("incomplete route setup accepted")
			}
		})
	}
	for _, slots := range []int{2, 4, 8} {
		if err := validateRouteValidationFlags(true, slots, full.key, true, true, true, false, true, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateRouteValidationFlags(false, 1, "", false, false, false, false, false, false); err != nil {
		t.Fatalf("default mode changed: %v", err)
	}
}

func TestRouteValidationRunRefusesIncompleteStartup(t *testing.T) {
	missingKeyPath := filepath.Join(t.TempDir(), "missing-public-key")
	for _, tt := range []struct {
		name  string
		slots int
		proxy bool
		want  string
	}{
		{"single slot", 1, true, "at least two configured tunnel slots"},
		{"no proxy", 2, false, "the complete authorized generation-bound runtime"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := run(1000, 1000, missingKeyPath, true, true, true, false, 2000, 2000, true,
				proxyFlags{enable: tt.proxy, uid: 3000, gid: 3000}, tt.slots, true, false, noRelay, activationExpectation{})
			if err == nil || !strings.HasPrefix(err.Error(), "route validation requires "+tt.want) {
				t.Fatalf("route configuration should be refused before worker, key, socket or kernel access: %v", err)
			}
		})
	}
	t.Run("shared probe identity", func(t *testing.T) {
		err := run(1000, 1000, missingKeyPath, true, true, true, false, 1000, 2000, true,
			proxyFlags{enable: true, uid: 3000, gid: 3000}, 2, true, false, noRelay, activationExpectation{})
		if err == nil || !strings.Contains(err.Error(), "separate non-root UID and GID") {
			t.Fatalf("route provisioning bypassed probe identity validation: %v", err)
		}
	})
}
