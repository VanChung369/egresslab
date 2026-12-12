//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

var noRelay = relayFlags{uid: -1, gid: -1}

func TestRelayFlagsRefused(t *testing.T) {
	uids, gids := []int{1000, 2000, 3000}, []int{1000, 2000, 3000}
	for name, relay := range map[string]relayFlags{
		"root":             {0, 4000},
		"agent UID":        {1000, 4000},
		"probe GID":        {4000, 2000},
		"proxy UID":        {3000, 4000},
		"GID missing":      {4000, -1},
		"UID missing":      {-1, 4000},
		"UID beyond uid_t": {1 << 32, 4000},
		"GID is (gid_t)-1": {4000, 1<<32 - 1},
	} {
		if err := validateRelayFlags(relay, uids, gids); err == nil || !strings.Contains(err.Error(), "separate non-root") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, relay := range []relayFlags{noRelay, {4000, 4000}} {
		if err := validateRelayFlags(relay, uids, gids); err != nil {
			t.Errorf("%v: %v", relay, err)
		}
	}
}

// run refuses the relay account before the store, the key, the socket or the kernel.
func TestRunRefusesRelayAsTheAgent(t *testing.T) {
	err := run(1000, 1000, "", false, false, false, false, -1, -1, false, proxyFlags{uid: -1, gid: -1}, 1, false, false,
		relayFlags{1000, 4000}, activationExpectation{})
	if err == nil || !strings.Contains(err.Error(), "relay requires") {
		t.Fatal(err)
	}
}

func TestOpenRelays(t *testing.T) {
	if relays, err := openRelays(noRelay, "/nonexistent"); relays != nil || err != nil {
		t.Fatalf("disabled: %v %v", relays, err)
	}
	dir := filepath.Join(t.TempDir(), "transport")
	if _, err := openRelays(relayFlags{4000, 4000}, dir); !errors.Is(err, transport.ErrStoreNotInitialized) {
		t.Fatalf("missing store: %v", err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the store was created")
	}
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Chmod(dir, 0o755)); err != nil {
		t.Fatal(err)
	}
	if _, err := openRelays(relayFlags{4000, 4000}, dir); err == nil {
		t.Fatal("store open to others accepted")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	relays, err := openRelays(relayFlags{4000, 4000}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(retireRelays(t.Context(), relays), retireRelays(t.Context(), nil)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := retireRelays(ctx, relays); !errors.Is(err, transport.ErrTransportRetirementUnconfirmed) {
		t.Fatalf("stray entry: %v", err)
	}
}
