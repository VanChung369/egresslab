//go:build linux

package helperipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// scalableProxyFixture serves every profile through one IPC server; each has its own namespace,
// destination and local TCP echo server.
type scalableProxyFixture struct {
	f            *tunnelFixture
	backend      *multiProfileTestBackend
	leases       []isolationLease
	destinations []netip.AddrPort
	socket       string
}

func newScalableProxyFixture(t *testing.T, slots int) *scalableProxyFixture {
	t.Helper()
	requireUnprivileged(t)

	f, backend, leases := newScalableAdmittedProfiles(t, slots)

	type route struct {
		destination netip.AddrPort
		address     string
	}

	routes := make(map[string]route)
	destinations := make([]netip.AddrPort, slots)

	now := time.Now()

	for i, lease := range leases {
		backend.byNamespace[lease.info.Namespace].window = 12 * time.Second

		lease.state.preparedLease.monitor = egressMonitorHealth{observedAt: now, checkedAt: now,
			expiresAt: now.Add(verifiedProbeEvidenceTTL)}

		destination := netip.AddrPortFrom(netip.MustParseAddr("93.184.216.34"), uint16(8443+i))
		echo := newProxyEcho(t)

		destinations[i] = destination
		routes[lease.info.Namespace] = route{destination: destination, address: echo.addr}
	}

	dial := func(ctx context.Context, namespace string, destination netip.AddrPort) (*net.TCPConn, error) {
		r, ok := routes[namespace]
		if !ok || r.destination != destination {
			return nil, errors.New("cross-profile dial")
		}

		var d net.Dialer

		conn, err := d.DialContext(ctx, "tcp4", r.address)
		if err != nil {
			return nil, err
		}

		return conn.(*net.TCPConn), nil
	}

	opts := ServerOptions{
		Verifier:  f.verifier,
		Labs:      f.labs,
		RuntimeID: multiProbeTestRuntimeID,
		ProxyUID:  1001,
		ProxyDial: dial,
	}

	socket := serveWith(t, func(ctx context.Context, listener *net.UnixListener) error {
		return ServeWith(ctx, listener, uint32(os.Getuid()), opts)
	})

	return &scalableProxyFixture{f: f, backend: backend, leases: leases, destinations: destinations, socket: socket}
}

func (p *scalableProxyFixture) capability(t *testing.T, profile int) helperauth.SignedCapability {
	t.Helper()

	intent, err := helperauth.NewOpenProxyStreamIntent(profileProxyBinding(t, p.leases[profile].info),
		p.destinations[profile])
	if err != nil {
		t.Fatal(err)
	}

	return *p.f.mint(intent).Capability
}

func (p *scalableProxyFixture) tryOpen(capability helperauth.SignedCapability) (*net.UnixConn, ProxyStreamAck, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	return OpenProxyStream(ctx, p.socket, capability)
}

// openBatch opens the streams at once, and fails only after every attempt has answered, so that no
// opened connection is left behind.
func (p *scalableProxyFixture) openBatch(t *testing.T, capabilities []helperauth.SignedCapability) []*net.UnixConn {
	t.Helper()

	type result struct {
		index int
		conn  *net.UnixConn
		ack   ProxyStreamAck
		err   error
	}

	results := make(chan result, len(capabilities))

	for i, capability := range capabilities {
		go func() {
			conn, ack, err := p.tryOpen(capability)
			results <- result{i, conn, ack, err}
		}()
	}

	conns := make([]*net.UnixConn, len(capabilities))

	var failure error

	for range capabilities {
		r := <-results

		if r.conn != nil {
			conn := r.conn
			t.Cleanup(func() { _ = conn.Close() })
		}

		if r.err != nil || !r.ack.OK || r.conn == nil {
			failure = errors.Join(failure, fmt.Errorf("stream %d refused: %+v %v", r.index, r.ack, r.err))
			continue
		}

		conns[r.index] = r.conn
	}

	if failure != nil {
		t.Fatal(failure)
	}

	return conns
}

func (p *scalableProxyFixture) requireCapacity(t *testing.T, want []int32) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		snapshot := p.f.labs.proxySlots.snapshot()

		var total int32

		match := true

		for i, lease := range p.leases {
			total += want[i]

			if snapshot.byProfile[lease.info.ProfileID] != want[i] {
				match = false
			}
		}

		if match && snapshot.total == total {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("capacity mismatch: %+v; want %v", snapshot, want)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func (p *scalableProxyFixture) requireRefused(t *testing.T, capability helperauth.SignedCapability, code string) {
	t.Helper()

	conn, _, err := p.tryOpen(capability)
	if conn != nil {
		_ = conn.Close()
	}

	if ErrorCode(err) != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}

// One profile takes its share and the whole burst pool, every other profile its reserved share: all
// 32 streams relay through the IPC server, each to its own profile's echo. A release through the
// server, with every general connection taken, ends only that profile's streams, and its capacity is
// reused.
func TestScalableProxyFairnessAndRelease(t *testing.T) {
	for _, slots := range []int{4, 8} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			p := newScalableProxyFixture(t, slots)

			reserved := int32(16 / slots)
			burst := int32(16)

			want := make([]int32, slots)
			streams := make([][]*net.UnixConn, slots)

			caps := make([]helperauth.SignedCapability, reserved+burst)
			for i := range caps {
				caps[i] = p.capability(t, 0)
			}

			streams[0] = p.openBatch(t, caps)
			want[0] = reserved + burst

			p.requireCapacity(t, want)

			over := p.capability(t, 0)
			p.requireRefused(t, over, CodeLabBusy)

			if err := p.f.verifier.Check(over, over.Claims.Intent); err != nil {
				t.Fatal("refusal consumed capability")
			}

			var remaining []helperauth.SignedCapability
			var owners []int

			for i := 1; i < slots; i++ {
				for range reserved {
					remaining = append(remaining, p.capability(t, i))
					owners = append(owners, i)
				}

				want[i] = reserved
			}

			for i, conn := range p.openBatch(t, remaining) {
				owner := owners[i]
				streams[owner] = append(streams[owner], conn)
			}

			p.requireCapacity(t, want)

			planes := make([]*proxyPlane, slots)
			seen := make(map[*proxyPlane]bool)

			for i, lease := range p.leases {
				plane := lease.state.proxyPlane.Load()
				if plane == nil || seen[plane] || !plane.streaming() {
					t.Fatal("incorrect proxy plane ownership")
				}

				seen[plane] = true
				planes[i] = plane

				for j, conn := range streams[i] {
					echoOnce(t, conn, fmt.Sprintf("profile-%d-stream-%d", i, j))
				}
			}

			retry := p.capability(t, 1)
			p.requireRefused(t, retry, CodeLabBusy)

			invalid := p.capability(t, slots-1)
			invalid.Signature = ""
			p.requireRefused(t, invalid, CodeAuthorizationDenied)

			p.requireCapacity(t, want)

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			resp, err := callRequest(ctx, p.socket, revokeRequest(t, p.f, p.leases[0].preparation))
			if err != nil || !resp.OK {
				t.Fatalf("release failed: %+v %v", resp, err)
			}

			requireStreamsClosed(t, streams[0]...)

			want[0] = 0
			p.requireCapacity(t, want)

			if planes[0].ctx.Err() == nil {
				t.Fatal("released plane survived")
			}

			for i, lease := range p.leases {
				record := p.f.labs.candidateRetirementSnapshot(lease.info.ReservationNonce)
				if record == nil || record.retired != (i == 0) {
					t.Fatal("incorrect retirement ownership")
				}

				if i == 0 {
					continue
				}

				if lease.state.proxyPlane.Load() != planes[i] || planes[i].ctx.Err() != nil {
					t.Fatal("unrelated plane changed")
				}

				for _, conn := range streams[i] {
					echoOnce(t, conn, "survived release")
				}
			}

			replacement := p.openBatch(t, []helperauth.SignedCapability{retry})[0]
			streams[1] = append(streams[1], replacement)
			want[1]++

			echoOnce(t, replacement, "reused capacity")
			p.requireCapacity(t, want)

			for _, group := range streams {
				for _, conn := range group {
					_ = conn.Close()
				}
			}

			p.requireCapacity(t, make([]int32, slots))
		})
	}
}

// A monitor fault of one profile, its stream relaying, closes that stream and retires that
// generation only; every other profile's stream keeps relaying.
func TestScalableProxyMonitorFault(t *testing.T) {
	for _, slots := range []int{4, 8} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			p := newScalableProxyFixture(t, slots)

			caps := make([]helperauth.SignedCapability, slots)
			for i := range slots {
				caps[i] = p.capability(t, i)
			}

			conns := p.openBatch(t, caps)
			planes := make([]*proxyPlane, slots)
			want := make([]int32, slots)

			for i, conn := range conns {
				echoOnce(t, conn, "before monitor fault")

				planes[i] = p.leases[i].state.proxyPlane.Load()
				if planes[i] == nil {
					t.Fatal("missing plane")
				}

				want[i] = 1
			}

			p.requireCapacity(t, want)

			victim := p.leases[0]

			// The victim's keeper lets its guard go between traffic windows.
			var release func()

			for deadline := time.Now().Add(10 * time.Second); ; {
				var ok bool

				if release, ok = p.f.labs.tryLockProfileOperationMode(victim.info.ProfileID,
					profileOperationMonitor); ok {
					break
				}

				if time.Now().After(deadline) {
					t.Fatal("monitor guard unavailable")
				}

				time.Sleep(5 * time.Millisecond)
			}

			var monitorErr error

			func() {
				defer release()

				p.backend.byNamespace[victim.info.Namespace].probeErr = errors.New("synthetic monitor failure")
				makeMonitorDue(victim)

				_, monitorErr = p.f.labs.monitorProfilePreparedLocked(context.Background(), victim.state)
			}()

			if !errors.Is(monitorErr, errLabFaulted) {
				t.Fatalf("monitor fault: %v", monitorErr)
			}

			requireStreamsClosed(t, conns[0])

			want[0] = 0
			p.requireCapacity(t, want)

			if planes[0].ctx.Err() == nil {
				t.Fatal("faulted plane survived")
			}

			for i, lease := range p.leases {
				record := p.f.labs.candidateRetirementSnapshot(lease.info.ReservationNonce)
				if record == nil || record.retired != (i == 0) {
					t.Fatal("incorrect retirement ownership")
				}

				if i == 0 {
					continue
				}

				if planes[i].ctx.Err() != nil || lease.state.proxyPlane.Load() != planes[i] {
					t.Fatal("monitor fault crossed profile boundary")
				}

				echoOnce(t, conns[i], "survived monitor fault")
			}

			if !p.f.labs.safety.allowsAuthorization() {
				t.Fatal("local fault blocked the helper")
			}
		})
	}
}
