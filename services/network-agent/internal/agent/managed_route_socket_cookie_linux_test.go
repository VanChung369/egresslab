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
	"testing"
	"time"
)

var errSocketCookieInventory = errors.New("invalid socket cookie inventory")

// udpCookieInventory maps the socket cookie to its local UDP port.
type udpCookieInventory map[uint64]uint16

func parseUDPCookieInventory(raw string) (udpCookieInventory, error) {
	result := make(udpCookieInventory)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return result, nil
	}

	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[0] != "UNCONN" && fields[0] != "ESTAB" {
			return nil, errSocketCookieInventory
		}
		for _, queue := range fields[1:3] {
			if _, err := strconv.ParseUint(queue, 10, 64); err != nil {
				return nil, errSocketCookieInventory
			}
		}

		_, rawPort, err := net.SplitHostPort(fields[3])
		if err != nil {
			return nil, errSocketCookieInventory
		}
		port, err := parseWireGuardListenPort(rawPort)
		if err != nil {
			return nil, errSocketCookieInventory
		}
		if _, _, err := net.SplitHostPort(fields[4]); err != nil {
			return nil, errSocketCookieInventory
		}

		var cookie uint64
		for _, field := range fields[5:] {
			value, ok := strings.CutPrefix(field, "sk:")
			if !ok {
				continue
			}
			if cookie != 0 {
				return nil, errSocketCookieInventory
			}
			cookie, err = strconv.ParseUint(value, 16, 64)
			if err != nil || cookie == 0 || cookie == ^uint64(0) {
				return nil, errSocketCookieInventory
			}
		}
		if cookie == 0 {
			return nil, errSocketCookieInventory
		}
		if _, exists := result[cookie]; exists {
			return nil, errSocketCookieInventory
		}
		result[cookie] = port
	}
	return result, nil
}

func readUDPCookieInventory(ctx context.Context, kernel kernelNetNSIdentity, file *os.File) (udpCookieInventory, error) {
	if file == nil {
		return nil, errSocketCookieInventory
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateNamespaceHandle(file); err != nil {
		return nil, err
	}
	ss, err := findSystemBinary("ss")
	if err != nil {
		return nil, err
	}
	raw, err := kernel.runPinnedCommand(ctx, file, ss, true, "-H", "-O", "-u", "-a", "-n", "-e")
	if err != nil {
		return nil, errors.Join(errSocketCookieInventory, err)
	}
	return parseUDPCookieInventory(string(raw))
}

func cookiesAtPort(inventory udpCookieInventory, port uint16) (udpCookieInventory, error) {
	if inventory == nil || port == 0 {
		return nil, errSocketCookieInventory
	}
	result := make(udpCookieInventory)
	for cookie, actualPort := range inventory {
		if actualPort == port {
			result[cookie] = actualPort
		}
	}
	if len(result) < 1 || len(result) > 2 {
		return nil, fmt.Errorf("%w: missing or ambiguous sockets", errSocketCookieInventory)
	}
	return result, nil
}

// requireCookiesAbsent checks unfiltered inventories. Cleanup authorization has its own checks.
func requireCookiesAbsent(observed udpCookieInventory, current ...udpCookieInventory) error {
	if len(observed) == 0 || len(current) == 0 {
		return errSocketCookieInventory
	}
	for _, inventory := range current {
		if inventory == nil {
			return errSocketCookieInventory
		}
		for cookie := range observed {
			if _, exists := inventory[cookie]; exists {
				return fmt.Errorf("%w: observed socket remains", errSocketCookieInventory)
			}
		}
	}
	return nil
}

func TestUDPCookieInventory(t *testing.T) {
	const ipv4 = "UNCONN 0 0 0.0.0.0:41001 0.0.0.0:* ino:0 sk:abc"
	const ipv6 = "UNCONN 0 0 [::]:41001 [::]:* ino:0 sk:def"
	const connected = "ESTAB 0 0 192.0.2.1:41002 192.0.2.2:41001 ino:123 sk:456"

	for _, tt := range []struct {
		name string
		raw  string
		want udpCookieInventory // nil means the inventory must be refused
	}{
		{"empty", "", udpCookieInventory{}},
		{"IPv4", ipv4, udpCookieInventory{0xabc: 41001}},
		{"IPv6", ipv6, udpCookieInventory{0xdef: 41001}},
		{"both", ipv4 + "\n" + ipv6, udpCookieInventory{0xabc: 41001, 0xdef: 41001}},
		{"connected UDP", connected, udpCookieInventory{0x456: 41002}},
		{"duplicate cookie", ipv4 + "\n" + strings.Replace(ipv4, "41001", "41002", 1), nil},
		{"missing cookie", "UNCONN 0 0 *:41001 *:* ino:0", nil},
		{"zero cookie", "UNCONN 0 0 *:41001 *:* sk:0", nil},
		{"no-cookie sentinel", "UNCONN 0 0 *:41001 *:* sk:ffffffffffffffff", nil},
		{"overflowing cookie", "UNCONN 0 0 *:41001 *:* sk:10000000000000000", nil},
		{"invalid cookie", "UNCONN 0 0 *:41001 *:* sk:xyz", nil},
		{"multiple cookies", ipv4 + " sk:def", nil},
		{"invalid state", "LISTEN 0 0 *:41001 *:* sk:abc", nil},
		{"invalid queue", "UNCONN bad 0 *:41001 *:* sk:abc", nil},
		{"invalid local port", "UNCONN 0 0 *:65536 *:* sk:abc", nil},
		{"invalid peer endpoint", "UNCONN 0 0 *:41001 unknown sk:abc", nil},
		{"malformed", "invalid row", nil},
		{"partial result", ipv4 + "\ninvalid", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseUDPCookieInventory(tt.raw)
			if tt.want == nil {
				if !errors.Is(err, errSocketCookieInventory) || got != nil {
					t.Fatalf("invalid inventory accepted: %v, %v", got, err)
				}
				return
			}
			if err != nil || got == nil || len(got) != len(tt.want) {
				t.Fatalf("unexpected inventory: %v, %v", got, err)
			}
			for cookie, wantPort := range tt.want {
				if got[cookie] != wantPort {
					t.Fatalf("cookie %x: got port %d, want %d", cookie, got[cookie], wantPort)
				}
			}
		})
	}
}

func TestCookiesAtPort(t *testing.T) {
	inventory := udpCookieInventory{0xabc: 41001, 0xdef: 41001, 0x123: 41002}
	got, err := cookiesAtPort(inventory, 41001)
	if err != nil || len(got) != 2 || got[0xabc] != 41001 || got[0xdef] != 41001 {
		t.Fatalf("unexpected socket set: %v, %v", got, err)
	}
	if _, err := cookiesAtPort(inventory, 50000); !errors.Is(err, errSocketCookieInventory) {
		t.Fatalf("missing socket was accepted: %v", err)
	}
	inventory[0x111] = 41001
	if _, err := cookiesAtPort(inventory, 41001); !errors.Is(err, errSocketCookieInventory) {
		t.Fatalf("ambiguous sockets were accepted: %v", err)
	}
}

func TestObservedSocketRetirement(t *testing.T) {
	observed := udpCookieInventory{0xabc: 41001, 0xdef: 41001}
	for _, tt := range []struct {
		name    string
		current []udpCookieInventory
		valid   bool
	}{
		{"empty inventory", []udpCookieInventory{{}}, true},
		{"unrelated socket", []udpCookieInventory{{0x123: 41002}}, true},
		{"port reused by another socket", []udpCookieInventory{{0x123: 41001}}, true},
		{"original socket remains", []udpCookieInventory{{0xabc: 41001}}, false},
		{"original cookie at another port", []udpCookieInventory{{0xabc: 42001}}, false},
		{"original cookie in another namespace", []udpCookieInventory{{}, {}, {0xdef: 42001}}, false},
		{"inventory unavailable", []udpCookieInventory{{}, nil}, false},
		{"no inventory", nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := requireCookiesAbsent(observed, tt.current...)
			if (err == nil) != tt.valid {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
	if err := requireCookiesAbsent(nil, udpCookieInventory{}); !errors.Is(err, errSocketCookieInventory) {
		t.Fatalf("missing observation was accepted: %v", err)
	}
}

func TestUDPCookiePortReuseRealKernel(t *testing.T) {
	requireDisposableKernel(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	ip, err := findSystemBinary("ip")
	if err != nil {
		t.Fatal(err)
	}
	kernel, err := newKernelNetNSIdentity(ip)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.Open("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	address := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	first, err := net.ListenUDP("udp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	address.Port = first.LocalAddr().(*net.UDPAddr).Port
	port := uint16(address.Port)

	before, err := readUDPCookieInventory(ctx, kernel, root)
	if err != nil {
		t.Fatal(err)
	}
	original, err := cookiesAtPort(before, port)
	if err != nil || len(original) != 1 {
		t.Fatalf("original socket inventory: got %d cookies, error %v", len(original), err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := net.ListenUDP("udp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	after, err := readUDPCookieInventory(ctx, kernel, root)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := cookiesAtPort(after, port)
	if err != nil || len(replacement) != 1 {
		t.Fatalf("replacement socket inventory: got %d cookies, error %v", len(replacement), err)
	}
	// This searches every port, including the one now occupied by the replacement.
	if err := requireCookiesAbsent(original, after); err != nil {
		t.Fatalf("original socket cookie remains after rebinding port %d: %v", port, err)
	}
	t.Log("same UDP port, different socket identity")
}
