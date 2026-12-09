//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The destination is assigned to the test runtime's loopback. The local listener accepts TCP
// through the entry tunnel and waits while the probe is inspected and cancelled during TLS.
func testRestrictedEntryWorker(t *testing.T, ctx context.Context, b *ManagedTunnelBackend, lab string) {
	t.Helper()
	const uid, gid = 61050, 61051
	m := b.sealed.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := newSystemManagedEntryProbeRunner(m, 0, gid); !errors.Is(err, ErrManagedProbeUnavailable) {
		t.Fatalf("root worker credential was accepted: %v", err)
	}
	run, err := newSystemManagedEntryProbeRunner(m, uid, gid)
	if err != nil {
		t.Fatal(err)
	}
	route := b.trackedRoute(lab)
	destination := netip.MustParseAddr(managedProbeIP)
	source, err := managedProbeHTTPSourceFor(managedCloudflareSourceID, destination)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(ctx, lab, source); !errors.Is(err, ErrProbeDestination) {
		t.Fatalf("worker accepted a lab name: %v", err)
	}
	func() {
		original := m.ids[route.hop]
		stale := original
		stale.Token = "egresslab-" + strings.Repeat("0", 32)
		m.ids[route.hop] = stale
		defer func() { m.ids[route.hop] = original }()
		if _, err := run(ctx, route.hop, source); !errors.Is(err, ErrNetNSStateUncertain) {
			t.Fatalf("worker accepted a mismatched namespace token: %v", err)
		}
	}()

	if _, err := m.run(ctx, "addr", "add", destination.String()+"/32", "dev", "lo"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := m.run(cleanupCtx, "addr", "del", destination.String()+"/32", "dev", "lo"); err != nil {
			t.Errorf("remove local worker destination: %v", err)
		}
	}()
	listener, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(netip.AddrPortFrom(destination, 443)))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	hop, err := os.Stat(filepath.Join(netNSRunDir, route.hop))
	if err != nil {
		t.Fatal(err)
	}
	before, err := entryWorkerNamespaceFDs(hop)
	if err != nil {
		t.Fatal(err)
	}
	err = b.sealed.firewall.withHopProbeWindowLocked(ctx, route.hop, route.permits, destination, func(probeCtx context.Context) error {
		if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		workerCtx, cancel := context.WithCancel(probeCtx)
		done := make(chan error, 1)
		go func() {
			body, err := run(workerCtx, route.hop, source)
			if len(body) != 0 || !errors.Is(err, context.Canceled) {
				done <- fmt.Errorf("worker did not return the expected cancellation: %v", err)
				return
			}
			done <- nil
		}()
		connection, inspectErr := listener.AcceptTCP()
		if inspectErr == nil {
			defer connection.Close()
			inspectErr = inspectRunningEntryWorker(probeCtx, m, route, connection, hop, uid, gid)
		}
		cancel()
		return errors.Join(inspectErr, <-done)
	})
	if err != nil {
		t.Fatal(err)
	}
	after, err := entryWorkerNamespaceFDs(hop)
	if err != nil || after != before {
		t.Fatalf("namespace descriptors before=%d after=%d: %v", before, after, err)
	}
	if busy, err := m.hasProcessesLocked(ctx, route.hop); err != nil || busy {
		t.Fatalf("worker still present after cancellation: %v", err)
	}
	if err := b.verifyRouteLocked(ctx, route); err != nil {
		t.Fatalf("route after worker cancellation: %v", err)
	}
	t.Log("restricted worker connected through the recorded hop, then cancellation reaped it and closed its namespace descriptor")
}

func inspectRunningEntryWorker(ctx context.Context, m *NetNSLabManager, route *managedRoute, connection *net.TCPConn,
	hop os.FileInfo, uid, gid int,
) error {
	address := connection.RemoteAddr().(*net.TCPAddr).AddrPort().Addr()
	if address != route.permits.entry {
		return fmt.Errorf("unexpected entry worker source address: %v", address)
	}
	pids, err := m.run(ctx, "netns", "pids", route.hop)
	if err != nil {
		return err
	}
	fields := strings.Fields(string(pids))
	if len(fields) != 1 {
		return fmt.Errorf("expected one entry worker process, found %d", len(fields))
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return errors.New("invalid entry worker PID")
	}
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	if bin, err := os.Readlink(filepath.Join(proc, "exe")); err != nil || bin != managedProbeBinary {
		return fmt.Errorf("entry process is not the probe binary: %v", err)
	}
	actual, err := os.Stat(filepath.Join(proc, "ns", "net"))
	if err != nil || !os.SameFile(hop, actual) {
		return fmt.Errorf("entry worker namespace mismatch: %v", err)
	}
	descriptors, err := os.ReadDir(filepath.Join(proc, "fd"))
	if err != nil {
		return err
	}
	for _, descriptor := range descriptors {
		if info, err := os.Stat(filepath.Join(proc, "fd", descriptor.Name())); err == nil && os.SameFile(hop, info) {
			return fmt.Errorf("entry worker keeps its hop namespace open as descriptor %s", descriptor.Name())
		}
	}
	status, err := os.ReadFile(filepath.Join(proc, "status"))
	if err != nil {
		return err
	}
	values := make(map[string]string)
	for _, line := range strings.Split(string(status), "\n") {
		key, value, ok := strings.Cut(line, ":")
		if ok {
			values[key] = strings.Join(strings.Fields(value), " ")
		}
	}
	for key, id := range map[string]int{"Uid": uid, "Gid": gid} {
		if values[key] != fmt.Sprintf("%d %d %d %d", id, id, id, id) {
			return fmt.Errorf("entry worker has unexpected %s: %q", key, values[key])
		}
	}
	if groups, found := values["Groups"]; !found || groups != "" || values["NoNewPrivs"] != "1" {
		return errors.New("entry worker privileges or groups were not cleared")
	}
	for _, key := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		if values[key] != "0000000000000000" {
			return fmt.Errorf("entry worker has unexpected %s: %q", key, values[key])
		}
	}
	return nil
}

func TestEntryProbeCommandArgs(t *testing.T) {
	source, err := managedProbeHTTPSourceFor(managedCloudflareSourceID, netip.MustParseAddr(managedProbeIP))
	if err != nil {
		t.Fatal(err)
	}

	args := entryProbeCommandArgs("/usr/bin/setpriv", 61050, 61051, source)
	worker := slices.Index(args, managedProbeBinary)

	if args[0] != "--net=/proc/self/fd/"+strconv.Itoa(EntryProbeNamespaceFD) || args[2] != "/usr/bin/setpriv" || worker < 0 ||
		!slices.Equal(args[worker+1:], []string{EntryProbeNamespaceFlag, strconv.Itoa(EntryProbeNamespaceFD), "--source",
			source.id, source.destination.String()}) {
		t.Fatalf("entry worker does not name its inherited namespace: %q", args)
	}
}

func entryWorkerNamespaceFDs(namespace os.FileInfo) (int, error) {
	const directory = "/proc/self/fd"
	entries, err := os.ReadDir(directory)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		info, err := os.Stat(filepath.Join(directory, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if os.SameFile(namespace, info) {
			count++
		}
	}
	return count, nil
}
