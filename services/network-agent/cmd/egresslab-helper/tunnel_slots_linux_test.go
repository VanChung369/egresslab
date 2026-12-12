//go:build linux

package main

import (
	"strings"
	"testing"
)

func TestResolveTunnelSlots(t *testing.T) {
	tests := []struct {
		name     string
		legacy   bool
		slots    int
		explicit bool
		want     int
		refuse   bool
	}{
		{"default", false, 1, false, 1, false},
		{"legacy", true, 1, false, 2, false},
		{"single", false, 1, true, 1, false},
		{"dual", false, 2, true, 2, false},
		{"four", false, 4, true, 4, false},
		{"eight", false, 8, true, 8, false},

		{"negative", false, -1, true, 0, true},
		{"zero", false, 0, true, 0, true},
		{"three", false, 3, true, 0, true},
		{"nine", false, 9, true, 0, true},
		{"conflict", true, 4, true, 0, true},
		{"same flags", true, 2, true, 0, true},
		{"explicit single", true, 1, true, 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveTunnelSlots(tt.legacy, tt.slots, tt.explicit)

			if tt.refuse {
				if err == nil {
					t.Fatal("invalid configuration accepted")
				}

				return
			}

			if err != nil || got != tt.want {
				t.Fatalf("got %d, %v", got, err)
			}
		})
	}
}

func TestMultiTunnelRequiresFullSetup(t *testing.T) {
	for _, slots := range []int{2, 4, 8} {
		if err := validateExperimentalTunnelSlots(slots, "/nonexistent/key", true, true, true, false, true,
			true); err != nil {
			t.Fatal(err)
		}

		if err := validateExperimentalTunnelSlots(slots, "/nonexistent/key", true, true, true, false, true,
			false); err == nil {
			t.Fatal("multi-tunnel enabled without proxy")
		}
	}
}

func TestInvalidTunnelSlotsRefusedEarly(t *testing.T) {
	for _, slots := range []int{-1, 0, 3, 5, 9} {
		err := run(1000, 1000, "", false, false, false, false, -1, -1, false, proxyFlags{false, -1, -1, false}, slots, false, false,
			noRelay, activationExpectation{})

		if err == nil || !strings.Contains(err.Error(), "invalid tunnel slot limit") {
			t.Fatalf("slots %d: %v", slots, err)
		}
	}
}
