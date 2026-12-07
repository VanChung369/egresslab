//go:build linux

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestParseWireGuardListenPort(t *testing.T) {
	tests := []struct {
		input string
		port  uint16
	}{
		{"51820\n", 51820},
		{"65535", 65535},
		{"1", 1},
		{"0", 0},
		{"65536", 0},
		{"-1", 0},
		{"invalid", 0},
		{"", 0},
		{"51820\n51821", 0},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := parseWireGuardListenPort(tt.input)
			if tt.port == 0 {
				if !errors.Is(err, ErrRouteSocketEvidence) {
					t.Fatalf("expected refusal: %v", err)
				}
				return
			}
			if err != nil || got != tt.port {
				t.Fatalf("got (%d, %v), want port %d", got, err, tt.port)
			}
		})
	}
}

func TestCountUDPPortRows(t *testing.T) {
	const ipv4 = "UNCONN 0 0 0.0.0.0:51820 0.0.0.0:*"
	const ipv6 = "UNCONN 0 0 [::]:51820 [::]:*"
	tests := []struct {
		name  string
		input string
		count int // negative for a refused inventory
	}{
		{"empty", "", 0},
		{"IPv4", ipv4, 1},
		{"IPv6", ipv6, 1},
		{"both families", ipv4 + "\n" + ipv6 + "\n", 2},
		{"wildcard IPv6", "UNCONN 0 0 *:51820 *:*", 1},
		{"wrong port", "UNCONN 0 0 0.0.0.0:51821 0.0.0.0:*", -1},
		{"out of range port", "UNCONN 0 0 0.0.0.0:117356 0.0.0.0:*", -1},
		{"malformed", "unexpected output", -1},
		{"malformed queue", "UNCONN unexpected 0 0.0.0.0:51820 0.0.0.0:*", -1},
		{"malformed peer", "UNCONN 0 0 0.0.0.0:51820 unexpected", -1},
		{"malformed inventory after valid row", ipv4 + "\nunexpected output", -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			count, err := countUDPPortRows(tt.input, 51820)
			if tt.count < 0 {
				if !errors.Is(err, ErrRouteSocketEvidence) || count != 0 {
					t.Fatalf("expected refusal with no count: (%d, %v)", count, err)
				}
				return
			}
			if err != nil || count != tt.count {
				t.Fatalf("got (%d, %v), want count %d", count, err, tt.count)
			}
		})
	}
}

func TestRouteSocketPlacement(t *testing.T) {
	root, hop, lab := new(os.File), new(os.File), new(os.File)
	const entryPort, exitPort uint16 = 41001, 41002

	type socketKey struct {
		file *os.File
		port uint16
	}
	validReader := func(overrides map[socketKey]int) socketReader {
		return func(_ context.Context, file *os.File, port uint16) (int, error) {
			if count, ok := overrides[socketKey{file, port}]; ok {
				return count, nil
			}
			if file == root && port == entryPort || file == hop && port == exitPort {
				return 2, nil
			}
			return 0, nil
		}
	}
	for _, count := range []int{1, 2} {
		reader := validReader(map[socketKey]int{{root, entryPort}: count, {hop, exitPort}: count})
		if err := verifyRouteSocketPlacement(context.Background(), reader, root, hop, lab, entryPort, exitPort); err != nil {
			t.Fatalf("valid placement with %d sockets per hop: %v", count, err)
		}
	}

	tests := []struct {
		name  string
		key   socketKey
		count int
	}{
		{"entry in hop", socketKey{hop, entryPort}, 1},
		{"entry in lab", socketKey{lab, entryPort}, 1},
		{"exit in root", socketKey{root, exitPort}, 1},
		{"exit in lab", socketKey{lab, exitPort}, 1},
		{"missing entry", socketKey{root, entryPort}, 0},
		{"missing exit", socketKey{hop, exitPort}, 0},
		{"ambiguous socket count", socketKey{root, entryPort}, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader := validReader(map[socketKey]int{tt.key: tt.count})
			err := verifyRouteSocketPlacement(context.Background(), reader, root, hop, lab, entryPort, exitPort)
			if !errors.Is(err, ErrRouteSocketEvidence) {
				t.Fatalf("expected refusal: %v", err)
			}
		})
	}

	t.Run("inventory failure", func(t *testing.T) {
		failed := errors.New("inventory failed")
		reader := func(context.Context, *os.File, uint16) (int, error) { return 2, failed }
		err := verifyRouteSocketPlacement(context.Background(), reader, root, hop, lab, entryPort, exitPort)
		if !errors.Is(err, ErrRouteSocketEvidence) || !errors.Is(err, failed) {
			t.Fatalf("expected refusal with inventory error: %v", err)
		}
	})

	t.Run("inventory diagnostic with exit status zero", func(t *testing.T) {
		kernel := kernelNetNSIdentity{nsenter: filepath.Join(t.TempDir(), "nsenter")}
		script := "#!/bin/sh\nprintf '%s\\n' 'UDP inventory failed' >&2\n"
		if err := os.WriteFile(kernel.nsenter, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open("/proc/self/ns/net")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()

		reader := func(ctx context.Context, requested *os.File, port uint16) (int, error) {
			if requested == lab && port == entryPort {
				data, err := kernel.runPinnedCommand(ctx, file, "ss", true)
				if err != nil {
					return 0, err
				}
				return countUDPPortRows(string(data), port)
			}
			return validReader(nil)(ctx, requested, port)
		}
		if err := verifyRouteSocketPlacement(context.Background(), reader, root, hop, lab, entryPort, exitPort); !errors.Is(err, ErrRouteSocketEvidence) {
			t.Fatalf("expected a diagnostic to invalidate the placement: %v", err)
		}
	})

	t.Run("invalid ports and canceled context never read sockets", func(t *testing.T) {
		reader := func(context.Context, *os.File, uint16) (int, error) {
			t.Fatal("socket inventory was called")
			return 0, nil
		}
		for _, ports := range [][2]uint16{{0, exitPort}, {entryPort, 0}, {entryPort, entryPort}} {
			err := verifyRouteSocketPlacement(context.Background(), reader, root, hop, lab, ports[0], ports[1])
			if !errors.Is(err, ErrRouteSocketEvidence) {
				t.Fatalf("expected refusal for ports %v: %v", ports, err)
			}
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := verifyRouteSocketPlacement(ctx, reader, root, hop, lab, entryPort, exitPort)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %v", err)
		}
	})
}
