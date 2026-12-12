//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

// Bounds the start's pass over relays an earlier helper left; a slot it cannot prove empty stays held.
const relayRetireTimeout = 40 * time.Second

// relayFlags name the account install-runtime.py creates for relays. Without them a start retires nothing.
type relayFlags struct {
	uid, gid int
}

func (r relayFlags) enabled() bool {
	return r.uid != -1 || r.gid != -1
}

// The account is the relays' alone: a start ends every tagged process of its UID or GID, and any
// untagged one holds every slot.
func validateRelayFlags(r relayFlags, uids, gids []int) error {
	if !r.enabled() {
		return nil
	}
	if !validID(r.uid) || !validID(r.gid) || slices.Contains(uids, r.uid) || slices.Contains(gids, r.gid) {
		return errors.New("relay requires a separate non-root UID and GID")
	}
	return nil
}

// A missing or unsafe store refuses the start: only the installer creates it.
func openRelays(r relayFlags, dir string) (*transport.RelayStore, error) {
	if !r.enabled() {
		if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
			log.Printf("relay store %s is not empty; without -relay-uid this start retires nothing", dir)
		}
		return nil, nil
	}
	relays, err := transport.OpenRelayStore(dir, uint32(r.uid), uint32(r.gid))
	if err != nil {
		return nil, fmt.Errorf("relay store %s: %w", dir, err)
	}
	return relays, nil
}

// Called once this helper holds the socket, so a second helper never touches the first one's relays,
// and under the signal context, so a stop during the pass still removes the socket.
func retireRelays(ctx context.Context, relays *transport.RelayStore) error {
	if relays == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, relayRetireTimeout)
	defer cancel()
	return relays.RetireAll(ctx)
}
