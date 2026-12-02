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

	"github.com/VanChung369/egresslab/services/network-agent/internal/dialtrace"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

type multiProxyFixture struct {
	f       *tunnelFixture
	backend *multiProfileTestBackend

	a, b isolationLease

	socket string

	windowsA chan struct{} // a signal for each window opened for A

	dialTraced chan bool // whether each dial's context carried a dial trace
}

var (
	multiProxyDestinationA = netip.MustParseAddrPort("93.184.216.34:443")
	multiProxyDestinationB = netip.MustParseAddrPort("93.184.216.34:8443")
)

func newMultiProxyFixture(t *testing.T) *multiProxyFixture {
	t.Helper()
	return newMultiProxyFixtureTraced(t, false)
}

func newMultiProxyFixtureTraced(t *testing.T, traced bool) *multiProxyFixture {
	t.Helper()

	requireUnprivileged(t)

	f, backend, a, b := newTwoAdmittedProfiles(t)

	// Twice the production dial budget of 6 s, so the keeper admits through its whole 6 s hold.
	for _, tunnel := range backend.byNamespace {
		tunnel.window = 12 * time.Second
	}

	windowsA := make(chan struct{}, 1)
	backend.byNamespace[a.info.Namespace].inWindow = func() {
		select {
		case windowsA <- struct{}{}:
		default:
		}
	}

	// As if the monitor had just renewed both: no monitor runs here, and windows open only while
	// the health is fresh enough.
	now := time.Now()
	for _, lease := range []isolationLease{a, b} {
		lease.state.preparedLease.monitor = egressMonitorHealth{observedAt: now, checkedAt: now,
			expiresAt: now.Add(verifiedProbeEvidenceTTL)}
	}

	echoA := newProxyEcho(t)
	echoB := newProxyEcho(t)

	dialTraced := make(chan bool, 64)

	dial := func(ctx context.Context, namespace string, destination netip.AddrPort) (*net.TCPConn, error) {
		select {
		case dialTraced <- dialtrace.From(ctx) != nil:
		default:
		}

		var address string

		switch {
		case namespace == a.info.Namespace && destination == multiProxyDestinationA:
			address = echoA.addr
		case namespace == b.info.Namespace && destination == multiProxyDestinationB:
			address = echoB.addr
		default:
			return nil, errors.New("cross-profile dial")
		}

		var d net.Dialer

		conn, err := d.DialContext(ctx, "tcp4", address)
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

		ProxyDialTrace: traced,
	}

	socket := serveWith(t, func(ctx context.Context, listener *net.UnixListener) error {
		return ServeWith(ctx, listener, uint32(os.Getuid()), opts)
	})

	return &multiProxyFixture{f: f, backend: backend, a: a, b: b, socket: socket, windowsA: windowsA,
		dialTraced: dialTraced}
}

// awaitNewWindowA returns once A's keeper has opened a window after this call: its whole hold is ahead.
func (p *multiProxyFixture) awaitNewWindowA(t *testing.T) {
	t.Helper()

	select {
	case <-p.windowsA:
	default:
	}

	select {
	case <-p.windowsA:
	case <-time.After(10 * time.Second):
		t.Fatal("A's keeper opened no window")
	}
}

func (p *multiProxyFixture) capability(t *testing.T, lease isolationLease, destination netip.AddrPort) helperauth.SignedCapability {
	t.Helper()

	intent, err := helperauth.NewOpenProxyStreamIntent(profileProxyBinding(t, lease.info), destination)
	if err != nil {
		t.Fatal(err)
	}

	return *p.f.mint(intent).Capability
}

func (p *multiProxyFixture) tryOpen(capability helperauth.SignedCapability) (*net.UnixConn, ProxyStreamAck, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	return OpenProxyStream(ctx, p.socket, capability)
}

func (p *multiProxyFixture) open(t *testing.T, capability helperauth.SignedCapability) *net.UnixConn {
	t.Helper()

	conn, ack, err := p.tryOpen(capability)
	if err != nil || !ack.OK {
		t.Fatalf("proxy stream refused: %+v %v", ack, err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

func (p *multiProxyFixture) openA(t *testing.T) *net.UnixConn {
	t.Helper()
	return p.open(t, p.capability(t, p.a, multiProxyDestinationA))
}

func (p *multiProxyFixture) openB(t *testing.T) *net.UnixConn {
	t.Helper()
	return p.open(t, p.capability(t, p.b, multiProxyDestinationB))
}

// requireStreamsClosed: each read ends with an error that is not a timeout.
func requireStreamsClosed(t *testing.T, conns ...*net.UnixConn) {
	t.Helper()

	for _, conn := range conns {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))

		_, err := conn.Read(make([]byte, 1))
		if err == nil {
			t.Fatal("a stream survived")
		}

		var networkErr net.Error
		if errors.As(err, &networkErr) && networkErr.Timeout() {
			t.Fatal("a stream was not closed")
		}
	}
}

// requireRetired reads both records through the retirement store's own lock.
func (p *multiProxyFixture) requireRetired(t *testing.T, retiredA, retiredB bool) {
	t.Helper()

	for _, check := range []struct {
		lease   isolationLease
		retired bool
	}{{p.a, retiredA}, {p.b, retiredB}} {
		record := p.f.labs.candidateRetirementSnapshot(check.lease.info.ReservationNonce)
		if record == nil || record.retired != check.retired {
			t.Fatalf("%s: retired %v, want %v", check.lease.info.ProfileID, record != nil && record.retired, check.retired)
		}
	}
}

// preparedLeases reads both leases under the lifecycle lock, after the server's goroutines wrote them.
func (p *multiProxyFixture) preparedLeases() (*preparedEgressLease, *preparedEgressLease) {
	p.f.labs.mu.RLock()
	defer p.f.labs.mu.RUnlock()

	return p.a.state.preparedLease, p.b.state.preparedLease
}

// requireCapacity waits for the helper's slot counts: the total and each profile's.
func (p *multiProxyFixture) requireCapacity(t *testing.T, wantA, wantB int32) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		snapshot := p.f.labs.proxySlots.snapshot()

		if snapshot.total == wantA+wantB && snapshot.byProfile[p.a.info.ProfileID] == wantA &&
			snapshot.byProfile[p.b.info.ProfileID] == wantB {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("capacity: total=%d, A=%d, B=%d", snapshot.total, snapshot.byProfile[p.a.info.ProfileID],
				snapshot.byProfile[p.b.info.ProfileID])
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// waitLabsQuiet waits until no keeper holds the lifecycle lock, after its planes ended.
func (p *multiProxyFixture) waitLabsQuiet(t *testing.T) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for !p.f.labs.mu.TryLock() {
		if time.Now().After(deadline) {
			t.Fatal("the keepers did not let go of the lifecycle lock")
		}

		time.Sleep(20 * time.Millisecond)
	}

	p.f.labs.mu.Unlock()
}

func TestMultiProxyIndependentPlanes(t *testing.T) {
	p := newMultiProxyFixture(t)

	a1 := p.openA(t)
	planeA := p.a.state.proxyPlane.Load()

	b1 := p.openB(t)
	planeB := p.b.state.proxyPlane.Load()

	a2 := p.openA(t)
	b2 := p.openB(t)

	echoOnce(t, a1, "profile A stream 1")
	echoOnce(t, b1, "profile B stream 1")
	echoOnce(t, a2, "profile A stream 2")
	echoOnce(t, b2, "profile B stream 2")

	if planeA == nil || planeB == nil || planeA == planeB || p.a.state.proxyPlane.Load() != planeA ||
		p.b.state.proxyPlane.Load() != planeB {
		t.Fatal("incorrect plane ownership")
	}

	if !planeA.streaming() || !planeB.streaming() {
		t.Fatal("planes are not running together")
	}

	p.requireCapacity(t, 2, 2)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	resp, err := callRequest(ctx, p.socket, revokeRequest(t, p.f, p.a.preparation))
	if err != nil || !resp.OK {
		t.Fatalf("A release failed: %+v %v", resp, err)
	}

	requireStreamsClosed(t, a1, a2)
	p.requireCapacity(t, 0, 2)

	echoOnce(t, b1, "B survived A release")
	echoOnce(t, b2, "B still running")

	if planeB.ctx.Err() != nil || p.b.state.proxyPlane.Load() != planeB {
		t.Fatal("A release replaced or closed B's plane")
	}

	p.requireRetired(t, true, false)
}

func TestMultiProxyGlobalStreamLimit(t *testing.T) {
	p := newMultiProxyFixture(t)

	var conns []*net.UnixConn

	for i := range maxProxyStreams {
		var conn *net.UnixConn
		if i%2 == 0 {
			conn = p.openA(t)
		} else {
			conn = p.openB(t)
		}

		conns = append(conns, conn)
		echoOnce(t, conn, "admitted")
	}

	p.requireCapacity(t, maxProxyStreams/2, maxProxyStreams/2)

	over := p.capability(t, p.b, multiProxyDestinationB)

	conn, _, err := p.tryOpen(over)
	if conn != nil {
		_ = conn.Close()
	}

	if ErrorCode(err) != CodeLabBusy {
		t.Fatalf("global limit bypassed: %v", err)
	}

	// A's slot is freed and taken by B, with the capability the full helper refused.
	_ = conns[0].Close()

	deadline := time.Now().Add(5 * time.Second)

	for p.f.labs.proxySlots.count() >= maxProxyStreams {
		if time.Now().After(deadline) {
			t.Fatal("stream slot leaked")
		}

		time.Sleep(20 * time.Millisecond)
	}

	replacement := p.open(t, over)
	p.requireCapacity(t, maxProxyStreams/2-1, maxProxyStreams/2+1)

	echoOnce(t, replacement, "reused capacity")
	echoOnce(t, conns[1], "B still alive")
	echoOnce(t, conns[2], "A still alive")
}

// A's monitor fault ends A's plane and streams and retires A's generation; B goes on.
// faultByMonitor runs lease's monitor check with a failing probe, between two of its windows and
// under its guard, as the monitor does; the tunnel is faulted and cleaned up.
func (p *multiProxyFixture) faultByMonitor(t *testing.T, lease isolationLease) {
	t.Helper()

	tunnel := p.backend.byNamespace[lease.info.Namespace]
	tunnel.probeErr = errors.New("synthetic probe failure")

	var release func()

	deadline := time.Now().Add(10 * time.Second)

	for {
		var ok bool
		if release, ok = p.f.labs.tryLockProfileOperationMode(lease.info.ProfileID, profileOperationLease); ok {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the keeper never let go of its guard")
		}

		time.Sleep(5 * time.Millisecond)
	}

	lease.state.preparedLease.monitor.checkedAt = time.Now().Add(-egressMonitorInterval)

	_, err := p.f.labs.monitorProfilePreparedLocked(context.Background(), lease.state)
	release()

	if !errors.Is(err, errLabFaulted) || tunnel.cleanups != 1 {
		t.Fatalf("%s was not faulted: %v", lease.info.ProfileID, err)
	}
}

func TestMultiProxyMonitorFault(t *testing.T) {
	p := newMultiProxyFixture(t)

	a1, b1 := p.openA(t), p.openB(t)
	a2, b2 := p.openA(t), p.openB(t)

	planeA, planeB := p.a.state.proxyPlane.Load(), p.b.state.proxyPlane.Load()

	p.faultByMonitor(t, p.a)

	requireStreamsClosed(t, a1, a2)

	echoOnce(t, b1, "B survived A's fault")
	echoOnce(t, b2, "B still running")

	if planeA.ctx.Err() == nil || planeB.ctx.Err() != nil || p.b.state.proxyPlane.Load() != planeB {
		t.Fatal("A's fault closed B's plane, or left A's open")
	}

	p.requireRetired(t, true, false)
}

// describePlane is a diagnostic for a plane that outlived what should have ended it.
func describePlane(plane *proxyPlane) string {
	if plane == nil {
		return "none"
	}

	plane.mu.Lock()
	defer plane.mu.Unlock()

	keeperDone := false
	select {
	case <-plane.keeperDone:
		keeperDone = true
	default:
	}

	return fmt.Sprintf("%p closing=%v cancelled=%v streams=%d queue=%d inflight=%d keeper_done=%v", plane, plane.closing,
		plane.ctx.Err() != nil, len(plane.streams), len(plane.queue), plane.inflight, keeperDone)
}

// A helper-wide block closes both planes and every stream, and no new stream is admitted.
func TestMultiProxyGlobalBlock(t *testing.T) {
	p := newMultiProxyFixture(t)

	a1, b1 := p.openA(t), p.openB(t)
	planeA, planeB := p.a.state.proxyPlane.Load(), p.b.state.proxyPlane.Load()

	release, ok := p.f.labs.tryLockProfileOperationMode("profile_00000000000000ee", profileOperationMetadata)
	if !ok {
		t.Fatal("foreign reader refused")
	}

	p.f.labs.blockNewAuthorizationLocked()
	release()

	for _, plane := range []struct {
		name  string
		plane *proxyPlane
		state *profileTunnelState
	}{{"A", planeA, p.a.state}, {"B", planeB, p.b.state}} {
		if plane.plane.ctx.Err() == nil {
			t.Fatalf("%s's plane survived the block: %s; published now: %s", plane.name, describePlane(plane.plane),
				describePlane(plane.state.proxyPlane.Load()))
		}
	}

	requireStreamsClosed(t, a1, b1)

	for _, capability := range []helperauth.SignedCapability{
		p.capability(t, p.a, multiProxyDestinationA),
		p.capability(t, p.b, multiProxyDestinationB),
	} {
		conn, _, err := p.tryOpen(capability)
		if conn != nil {
			_ = conn.Close()
		}

		if err == nil {
			t.Fatal("a stream was admitted after the block")
		}
	}

	if p.f.labs.safety.allowsAuthorization() || p.f.labs.safety.hasLostOwnership() {
		t.Fatal("the block left authorization, or became a containment")
	}

	// The windows it cancelled fault their tunnels; a generation is retired only by a confirmed cleanup.
	p.waitLabsQuiet(t)

	for _, lease := range []isolationLease{p.a, p.b} {
		record := p.f.labs.candidateRetirementSnapshot(lease.info.ReservationNonce)

		p.f.labs.mu.RLock()
		cleanups := p.backend.byNamespace[lease.info.Namespace].cleanups
		p.f.labs.mu.RUnlock()

		if record == nil || record.retired && cleanups != 1 {
			t.Fatalf("%s: retired without a confirmed cleanup", lease.info.ProfileID)
		}
	}
}

// A registry that stops naming the owner while a stream is admitted is contained: every plane and
// stream ends, the leases are dropped once the keepers let go, and nothing is retired.
func TestMultiProxyRegistryDivergence(t *testing.T) {
	p := newMultiProxyFixture(t)

	a1, b1 := p.openA(t), p.openB(t)
	echoOnce(t, a1, "A before divergence")

	planeA, planeB := p.a.state.proxyPlane.Load(), p.b.state.proxyPlane.Load()

	// Inside a window, so the keeper's admission meets the divergence first, not the next window. Only
	// A's lab disagrees with its tunnel, so B's keeper cannot contain first from its own window.
	p.awaitNewWindowA(t)

	lab, _ := p.f.labs.labs.get(p.a.info.ProfileID)
	lab.Namespace = "egresslab-lab-00000000000000ff"
	p.f.labs.labs.set(p.a.info.ProfileID, lab)

	conn, _, err := p.tryOpen(p.capability(t, p.a, multiProxyDestinationA))
	if conn != nil {
		_ = conn.Close()
	}

	if ErrorCode(err) != CodeStateUncertain {
		t.Fatalf("a stream was admitted on a diverged registry: %v", err)
	}

	if !p.f.labs.safety.hasLostOwnership() || planeA.ctx.Err() == nil || planeB.ctx.Err() == nil {
		t.Fatal("the divergence was not contained")
	}

	requireStreamsClosed(t, a1, b1)
	p.waitLabsQuiet(t)

	if p.f.labs.safety.hasPendingContainment() {
		t.Fatal("the containment was not finalized")
	}

	if leaseA, leaseB := p.preparedLeases(); leaseA != nil || leaseB != nil {
		t.Fatal("a lease outlived the containment")
	}

	if ka, kb := p.backend.byNamespace[p.a.info.Namespace], p.backend.byNamespace[p.b.info.Namespace]; ka.cleanups != 0 ||
		kb.cleanups != 0 {
		t.Fatal("a quarantined tunnel was cleaned up")
	}

	p.requireRetired(t, false, false)
}

// Both refusals of the owner, called as the keeper does, under the lifecycle lock.
func TestProxyAdmissionRefusesOwner(t *testing.T) {
	for _, mode := range []string{"registry divergence", "lease mismatch"} {
		t.Run(mode, func(t *testing.T) {
			f, _, a, b := newTwoAdmittedProfiles(t)

			planeA := newPreparedTestPlane(t, a.state.preparedLease)
			planeA.uid = 1001
			a.state.proxyPlane.Store(planeA)

			planeB := newPreparedTestPlane(t, b.state.preparedLease)
			planeB.uid = 1001
			b.state.proxyPlane.Store(planeB)

			r := profileProxyRequest(t, f, profileProxyBinding(t, a.info))
			k := proxyKeeper{verifier: f.verifier, runtimeID: multiProbeTestRuntimeID, uid: 1001}

			release, ok := f.labs.tryLockProfileOperationMode(a.info.ProfileID, profileOperationDataPlane)
			if !ok {
				t.Fatal("A's guard refused")
			}

			switch mode {
			case "registry divergence":
				f.labs.tunnelStates.setForTest(a.info.ProfileID,
					&profileTunnelState{tunnelProfile: a.state.tunnelProfile, namespace: a.state.namespace})
			case "lease mismatch":
				a.state.candidateGeneration = ipcGenerationB
			}

			_, err := f.labs.authorizeProxyRequestLocked(a.state, planeA, r.req, k)

			pendingContainment := f.labs.safety.hasPendingContainment()
			release()

			if !errors.Is(err, errLabUncertain) || planeA.ctx.Err() == nil || planeB.ctx.Err() == nil ||
				f.labs.safety.allowsAuthorization() {
				t.Fatalf("the refusal did not stop every plane: %v", err)
			}

			if mode == "registry divergence" {
				if !pendingContainment || !f.labs.safety.hasLostOwnership() {
					t.Fatal("the divergence was not contained")
				}

				return
			}

			if f.labs.safety.hasLostOwnership() || a.state.preparedLease != nil || b.state.preparedLease == nil {
				t.Fatal("a mismatch must drop only its own lease")
			}

			for _, lease := range []isolationLease{a, b} {
				if record := f.labs.candidateRetirementSnapshot(lease.info.ReservationNonce); record == nil || record.retired {
					t.Fatal("a refused admission proved a retirement")
				}
			}
		})
	}
}

// With two tunnel slots one profile reaches its reserved share and the burst pool, no more; the other
// still has its reserved share; an unsigned request takes no slot; a refusal for capacity consumes
// nothing.
func TestMultiProxyProfileShare(t *testing.T) {
	p := newMultiProxyFixture(t)

	reserved, burst, ok := proxyCapacityShares(2)
	if !ok {
		t.Fatal("missing capacity policy")
	}

	var connsA, connsB []*net.UnixConn

	for range reserved + burst {
		conn := p.openA(t)
		connsA = append(connsA, conn)
		echoOnce(t, conn, "A stream")
	}

	p.requireCapacity(t, reserved+burst, 0)

	over := p.capability(t, p.a, multiProxyDestinationA)

	conn, _, err := p.tryOpen(over)
	if conn != nil {
		_ = conn.Close()
	}

	if ErrorCode(err) != CodeLabBusy {
		t.Fatalf("profile exceeded its share: %v", err)
	}

	// B connects although A used up the burst pool.
	for range reserved {
		conn := p.openB(t)
		connsB = append(connsB, conn)
		echoOnce(t, conn, "B reserved stream")
	}

	p.requireCapacity(t, reserved+burst, reserved)

	invalid := p.capability(t, p.b, multiProxyDestinationB)
	invalid.Signature = ""

	conn, _, err = p.tryOpen(invalid)
	if conn != nil {
		_ = conn.Close()
	}

	if ErrorCode(err) != CodeAuthorizationDenied {
		t.Fatalf("invalid signature accepted: %v", err)
	}

	p.requireCapacity(t, reserved+burst, reserved)

	// One of A's slots is freed: the capability refused before is still usable.
	_ = connsA[0].Close()

	p.requireCapacity(t, reserved+burst-1, reserved)

	replacement := p.open(t, over)

	echoOnce(t, replacement, "A reused capacity")
	echoOnce(t, connsB[0], "B unaffected")

	p.requireCapacity(t, reserved+burst, reserved)
}

// A profile's slots drain once its streams close, by a release or a fault, and a profile taking its
// place then finds its reserved share. Nothing frees a slot by force: only the handlers' own return.
func TestMultiProxyCapacityDrains(t *testing.T) {
	for _, mode := range []string{"release", "monitor fault"} {
		t.Run(mode, func(t *testing.T) {
			p := newMultiProxyFixture(t)

			reserved, burst, ok := proxyCapacityShares(2)
			if !ok {
				t.Fatal("missing capacity policy")
			}

			for range reserved + burst {
				echoOnce(t, p.openA(t), "A stream")
			}

			var connsB []*net.UnixConn
			for range reserved {
				conn := p.openB(t)
				connsB = append(connsB, conn)
				echoOnce(t, conn, "B stream")
			}

			p.requireCapacity(t, reserved+burst, reserved)

			switch mode {
			case "release":
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()

				if resp, err := callRequest(ctx, p.socket, revokeRequest(t, p.f, p.b.preparation)); err != nil || !resp.OK {
					t.Fatalf("B release failed: %+v %v", resp, err)
				}
			case "monitor fault":
				p.faultByMonitor(t, p.b)
			}

			requireStreamsClosed(t, connsB...)
			p.requireCapacity(t, reserved+burst, 0)

			// A profile in B's place finds its whole reserved share, while A keeps its own.
			const successor = "profile_00000000000000cc"

			for range reserved {
				release, ok := p.f.labs.proxySlots.tryAcquire(successor, 2)
				if !ok {
					t.Fatal("the successor's reserved share is still held")
				}
				defer release()
			}

			if release, ok := p.f.labs.proxySlots.tryAcquire(successor, 2); ok {
				release()
				t.Fatal("the successor got more than its share beside A's burst")
			}
		})
	}
}

// With every general slot held by a stream and pending connections that send nothing, a control
// request is still answered: streams and unread connections never take the control reserve.
func TestMultiProxyControlReserve(t *testing.T) {
	p := newMultiProxyFixture(t)

	for i := range maxProxyStreams {
		var conn *net.UnixConn
		if i%2 == 0 {
			conn = p.openA(t)
		} else {
			conn = p.openB(t)
		}

		echoOnce(t, conn, "stream")
	}

	p.requireCapacity(t, maxProxyStreams/2, maxProxyStreams/2)

	// Connections that never send their request: they hold pending slots, not the reserve.
	for range controlConnections {
		idle, err := net.Dial("unix", p.socket)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = idle.Close() })
	}

	conn, _, err := p.tryOpen(p.capability(t, p.a, multiProxyDestinationA))
	if conn != nil {
		_ = conn.Close()
	}

	if ErrorCode(err) != CodeLabBusy {
		t.Fatalf("a stream beyond the general pool: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := callRequest(ctx, p.socket, Request{Version: Version, Operation: OpHelperInfo})
	if err != nil || !resp.OK {
		t.Fatalf("control request refused beside full streams: %+v %v", resp, err)
	}
}
