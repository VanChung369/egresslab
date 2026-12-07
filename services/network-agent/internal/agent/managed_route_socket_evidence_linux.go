//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

var ErrRouteSocketEvidence = errors.New("route socket evidence unavailable")

// routeSocketEvidence records the placement of sockets for one live route generation.
// Retirement requires its own kernel proof.
type routeSocketEvidence struct {
	generation string

	rootIdentity [2]uint64
	hopIdentity  netnsIdentity
	labIdentity  netnsIdentity

	entryPort uint16
	exitPort  uint16
}

type socketReader func(context.Context, *os.File, uint16) (int, error)

func parseWireGuardListenPort(raw string) (uint16, error) {
	port, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 16)
	if err != nil || port == 0 {
		return 0, ErrRouteSocketEvidence
	}
	return uint16(port), nil
}

// countUDPPortRows accepts the numeric, headerless UDP inventory returned by ss.
func countUDPPortRows(raw string, port uint16) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}

	rows := strings.Split(raw, "\n")
	for _, line := range rows {
		fields := strings.Fields(line)
		if len(fields) != 5 || fields[0] != "UNCONN" {
			return 0, ErrRouteSocketEvidence
		}
		for _, queue := range fields[1:3] {
			if _, err := strconv.ParseUint(queue, 10, 64); err != nil {
				return 0, ErrRouteSocketEvidence
			}
		}

		_, value, err := net.SplitHostPort(fields[3])
		if err != nil {
			return 0, ErrRouteSocketEvidence
		}
		actual, err := parseWireGuardListenPort(value)
		if err != nil || actual != port {
			return 0, ErrRouteSocketEvidence
		}
		if _, _, err := net.SplitHostPort(fields[4]); err != nil {
			return 0, ErrRouteSocketEvidence
		}
	}
	return len(rows), nil
}

// The caller holds manager.mu exclusively.
func (b *ManagedTunnelBackend) captureRouteSocketEvidenceLocked(ctx context.Context, r *managedRoute) (routeSocketEvidence, error) {
	if r == nil || !r.complete || r.entry == nil || r.exit == nil || r.entry.unusable() || r.exit.unusable() ||
		r.generation == "" || r.entry.generation != r.generation || r.exit.generation != r.generation {
		return routeSocketEvidence{}, ErrRouteSocketEvidence
	}
	if b.trackedRoute(r.lab) != r {
		return routeSocketEvidence{}, ErrRouteSocketEvidence
	}
	if err := b.verifyRouteLocked(ctx, r); err != nil {
		return routeSocketEvidence{}, fmt.Errorf("%w: verify route before observation: %w", ErrRouteSocketEvidence, err)
	}

	m := b.sealed.manager
	kernel, ok := m.identity.(kernelNetNSIdentity)
	hopID, labID := m.ids[r.hop], m.ids[r.lab]
	if !ok || !hopID.valid() || !labID.valid() {
		return routeSocketEvidence{}, ErrRouteSocketEvidence
	}

	root, err := os.Open("/proc/self/ns/net")
	if err != nil {
		return routeSocketEvidence{}, fmt.Errorf("%w: %w", ErrRouteSocketEvidence, err)
	}
	defer root.Close()
	if err := validateNamespaceHandle(root); err != nil {
		return routeSocketEvidence{}, fmt.Errorf("%w: %w", ErrRouteSocketEvidence, err)
	}
	rootID, err := inodeOf(int(root.Fd()))
	if err != nil {
		return routeSocketEvidence{}, fmt.Errorf("%w: %w", ErrRouteSocketEvidence, err)
	}

	wg, err := findSystemBinary("wg")
	if err != nil {
		return routeSocketEvidence{}, fmt.Errorf("%w: %w", ErrRouteSocketEvidence, err)
	}
	ss, err := findSystemBinary("ss")
	if err != nil {
		return routeSocketEvidence{}, fmt.Errorf("%w: %w", ErrRouteSocketEvidence, err)
	}
	readPort := func(file *os.File) (uint16, error) {
		raw, err := kernel.runPinnedCommand(ctx, file, wg, true, "show", labWGInterface, "listen-port")
		if err != nil {
			return 0, err
		}
		return parseWireGuardListenPort(string(raw))
	}
	readSockets := func(ctx context.Context, file *os.File, port uint16) (int, error) {
		raw, err := kernel.runPinnedCommand(ctx, file, ss, true, "-H", "-u", "-a", "-n", "sport", "=", ":"+strconv.Itoa(int(port)))
		if err != nil {
			return 0, err
		}
		return countUDPPortRows(string(raw), port)
	}

	var entryPort, exitPort uint16
	err = withOwnedNamespace(ctx, r.hop, hopID, func(hop *os.File) error {
		if err := verifyRouteSocketToken(ctx, kernel, hop, hopID); err != nil {
			return err
		}
		err := withOwnedNamespace(ctx, r.lab, labID, func(lab *os.File) error {
			if err := verifyRouteSocketToken(ctx, kernel, lab, labID); err != nil {
				return err
			}

			var err error
			if entryPort, err = readPort(hop); err != nil {
				return fmt.Errorf("read entry listen port: %w", err)
			}
			if exitPort, err = readPort(lab); err != nil {
				return fmt.Errorf("read exit listen port: %w", err)
			}
			if err := verifyRouteSocketPlacement(ctx, readSockets, root, hop, lab, entryPort, exitPort); err != nil {
				return err
			}
			for _, expected := range []struct {
				file *os.File
				port uint16
			}{{hop, entryPort}, {lab, exitPort}} {
				again, err := readPort(expected.file)
				if err != nil {
					return err
				}
				if again != expected.port {
					return errors.New("listen port changed during observation")
				}
			}
			return verifyRouteSocketToken(ctx, kernel, lab, labID)
		})
		if err != nil {
			return err
		}
		return verifyRouteSocketToken(ctx, kernel, hop, hopID)
	})
	if err != nil {
		return routeSocketEvidence{}, fmt.Errorf("%w: %w", ErrRouteSocketEvidence, err)
	}
	if err := b.verifyRouteLocked(ctx, r); err != nil {
		return routeSocketEvidence{}, fmt.Errorf("%w: verify route after observation: %w", ErrRouteSocketEvidence, err)
	}
	return routeSocketEvidence{generation: r.generation, rootIdentity: rootID, hopIdentity: hopID,
		labIdentity: labID, entryPort: entryPort, exitPort: exitPort}, nil
}

func verifyRouteSocketToken(ctx context.Context, kernel kernelNetNSIdentity, file *os.File, id netnsIdentity) error {
	token, err := kernel.loopbackAlias(ctx, file)
	if err != nil {
		return err
	}
	if token != id.Token {
		return fmt.Errorf("%w: namespace token mismatch", ErrNetNSStateUncertain)
	}
	return nil
}

func verifyRouteSocketPlacement(ctx context.Context, read socketReader, root, hop, lab *os.File, entryPort, exitPort uint16) error {
	// Equal ports across namespaces can be legitimate. A port inventory cannot distinguish them.
	if entryPort == 0 || exitPort == 0 || entryPort == exitPort {
		return fmt.Errorf("%w: missing or ambiguous listen ports", ErrRouteSocketEvidence)
	}

	checks := []struct {
		file    *os.File
		port    uint16
		present bool
	}{
		{root, entryPort, true}, {hop, entryPort, false}, {lab, entryPort, false},
		{root, exitPort, false}, {hop, exitPort, true}, {lab, exitPort, false},
	}
	for _, check := range checks {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, err := read(ctx, check.file, check.port)
		if err != nil {
			return fmt.Errorf("%w: read UDP inventory: %w", ErrRouteSocketEvidence, err)
		}
		// A WireGuard device may have both an IPv4 and an IPv6 socket.
		if check.present && (count < 1 || count > 2) || !check.present && count != 0 {
			return fmt.Errorf("%w: unexpected UDP socket placement or count", ErrRouteSocketEvidence)
		}
	}
	return nil
}
