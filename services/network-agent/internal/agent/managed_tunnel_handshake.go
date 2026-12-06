package agent

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// hopHandshake is one hop's "wg show wg0 latest-handshakes" and the peer it must name.
type hopHandshake struct {
	raw, peer string
}

// readHandshakesLocked reads the lab's wg0, the single hop or a route's exit, then a route's entry in
// its hop namespace. The caller must hold manager.mu.
func (b *ManagedTunnelBackend) readHandshakesLocked(ctx context.Context, t *managedTunnel) ([]hopHandshake, error) {
	hops := []*managedTunnel{t}
	if t.route != nil {
		hops = append(hops, t.route.entry)
	}

	read := make([]hopHandshake, 0, len(hops))

	for _, hop := range hops {
		raw, err := b.vpn.runWG(ctx, hop.namespace, nil, "show", labWGInterface, "latest-handshakes")
		if err != nil {
			return nil, ErrManagedHandshake
		}

		read = append(read, hopHandshake{raw: raw, peer: hop.peer.peerPublicKey})
	}

	return read, nil
}

// oldestHandshake judges each hop's handshake at now on its own, so none may postdate now or be too old,
// and returns the oldest: the evidence's handshake.
func oldestHandshake(read []hopHandshake, now time.Time) (time.Time, error) {
	var oldest time.Time

	for i, hop := range read {
		at, err := parseManagedHandshake(hop.raw, hop.peer, now)
		if err != nil {
			return time.Time{}, err
		}

		if i == 0 || at.Before(oldest) {
			oldest = at
		}
	}

	return oldest, nil
}

// requireExitCrossedEntryLocked: a route's exit handshake, just judged, went out through the entry,
// so the hop's output permit counted packets. Read after the handshakes: one they report predates the
// count. The caller must hold manager.mu.
func (b *ManagedTunnelBackend) requireExitCrossedEntryLocked(ctx context.Context, t *managedTunnel) error {
	r := t.route
	if r == nil {
		return nil
	}

	packets, err := b.sealed.firewall.requireHopPolicyLocked(ctx, r.hop, r.permits)
	if err != nil {
		return err
	}

	if packets == 0 {
		return fmt.Errorf("%w: no exit packet crossed the hop permit", ErrManagedHandshake)
	}

	return nil
}

// checkHandshakeFormats checks each hop's peer and format, for when no age can be judged.
func checkHandshakeFormats(read []hopHandshake) error {
	for _, hop := range read {
		if _, err := parseManagedHandshakeSeconds(hop.raw, hop.peer); err != nil {
			return err
		}
	}

	return nil
}

// parseManagedHandshake reads "wg show wg0 latest-handshakes" for exactly the expected peer.
func parseManagedHandshake(output, expectedPeer string, now time.Time) (time.Time, error) {
	seconds, err := parseManagedHandshakeSeconds(output, expectedPeer)
	if err != nil || seconds > now.Unix() || now.Unix()-seconds > int64(maxManagedHandshakeAge/time.Second) {
		return time.Time{}, ErrManagedHandshake
	}

	return time.Unix(seconds, 0).UTC(), nil
}

// parseManagedHandshakeSeconds checks the peer and the format, which need no clock.
func parseManagedHandshakeSeconds(output, expectedPeer string) (int64, error) {
	fields := strings.Split(strings.TrimSpace(output), "\t")
	if len(fields) != 2 || fields[0] != expectedPeer {
		return 0, ErrManagedHandshake
	}

	seconds, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || seconds <= 0 || strconv.FormatInt(seconds, 10) != fields[1] {
		return 0, ErrManagedHandshake
	}

	return seconds, nil
}
