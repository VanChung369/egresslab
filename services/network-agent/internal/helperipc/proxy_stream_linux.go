//go:build linux

package helperipc

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/VanChung369/egresslab/services/network-agent/internal/dialtrace"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	// proxyFirstWindowWait bounds how long a new stream waits for a traffic window and its dial.
	proxyFirstWindowWait = 45 * time.Second

	// proxyWindowHold caps one window, so a due monitor check never waits long.
	proxyWindowHold = 6 * time.Second

	proxyWindowRetry = 250 * time.Millisecond

	proxyCloseDrain = 2 * time.Second
	proxyClosePoll  = 20 * time.Millisecond
)

// A window admits a new dial only while proxyDialBudget of it is left (the agent's 4 s dial timeout
// and proxyDialReserve); later requests wait for the next window. Every dial ends proxyDialReserve
// before the window's deadline, so its worker's cleanup never runs the window past it. Variables
// for tests.
var (
	proxyDialBudget  = 6 * time.Second
	proxyDialReserve = 2 * time.Second
)

// proxyDialsTraced counts traced dials in progress; proxyDialTraceSeq numbers the trace lines, so a
// line the detached log dropped shows as a gap.
var (
	proxyDialsTraced  atomic.Int32
	proxyDialTraceSeq atomic.Uint64
)

// traceAnswered logs t once, after the request's answer. intent is nil until the request's shape was
// checked, so an unchecked profile ID never reaches the log.
func traceAnswered(t *dialtrace.Trace, intent *helperauth.Intent, result string) {
	if t == nil || t.Answered != 0 {
		return
	}

	t.Answered = dialtrace.Now()
	t.Result = result

	profile := "-"
	if intent != nil {
		profile = intent.ProfileID
	}

	logDetached("proxy dial trace: %s", t.Line(proxyDialTraceSeq.Add(1), profile))
}

// ProxyDialer opens one TCP connection inside namespace as the proxy user (agent.ProxyDialer).
type ProxyDialer func(ctx context.Context, namespace string, destination netip.AddrPort) (*net.TCPConn, error)

// proxyKeeper is what the keeper needs from the server; it never comes from a request. The timings
// are fixed when the request arrives.
type proxyKeeper struct {
	verifier    *helperauth.Verifier
	runtimeID   string
	uid         uint32
	dial        ProxyDialer
	dialBudget  time.Duration
	dialReserve time.Duration
}

func validateProxyRequest(req Request, v *helperauth.Verifier) error {
	if req.Version != Version || req.Operation != helperauth.OpOpenProxyStream || req.Intent == nil ||
		req.Capability == nil || v == nil || !helperauth.ValidOpenProxyStreamIntent(*req.Intent) {
		return errLabInvalid
	}

	if _, ok := req.Intent.ProxyDestination(); !ok {
		return errLabInvalid
	}

	return nil
}

// The capability is consumed on arrival, so the wait for a window cannot outlast it. Binding it to
// the prepared lease waits for the window.
func consumeProxyRequest(req Request, v *helperauth.Verifier) error {
	if err := validateProxyRequest(req, v); err != nil {
		return err
	}

	if v.VerifyAndConsume(*req.Capability, *req.Intent) != nil {
		return errLabAuthorization
	}

	return nil
}

// authorizeProxyRequestLocked binds the consumed request to the keeper's own attempt and plane, the
// prepared lease of this helper epoch and fresh monitoring health. The caller is inside the
// profile's traffic window, holding l.mu's read lock with the profile's guard.
func (l *LabLifecycle) authorizeProxyRequestLocked(state *profileTunnelState, plane *proxyPlane, req Request,
	k proxyKeeper) (netip.AddrPort, error) {
	v := k.verifier

	if state == nil || plane == nil || req.Intent == nil || req.Capability == nil || v == nil {
		return netip.AddrPort{}, errLabAuthorization
	}

	// Consumed on arrival: it must still be unexpired now, by a clock that is not behind.
	if !v.Unexpired(*req.Capability) || req.Capability.Claims.Intent != *req.Intent {
		return netip.AddrPort{}, errLabAuthorization
	}

	if !l.safety.allowsAuthorization() || state.proxyPlane.Load() != plane || plane.ctx.Err() != nil ||
		plane.uid != k.uid || !plane.matchesProxyIntent(*req.Intent) {
		return netip.AddrPort{}, errLabAuthorization
	}

	p := state.preparedLease
	if p == nil || !p.monitor.fresh(time.Now()) || !plane.matchesPreparedLease(p) {
		return netip.AddrPort{}, errLabAuthorization
	}

	// Queued before its release began waiting.
	if l.proxyReleases.waiting(plane.revocationIntent) {
		return netip.AddrPort{}, errLabBusy
	}

	// A registry that no longer names the owner is contained, not just refused.
	lab, err := l.preparedOwnerLocked(state, p)
	if err != nil {
		return netip.AddrPort{}, l.refusePreparedOwnerLocked(state, err)
	}
	if state.doubleHop {
		return netip.AddrPort{}, errLabUnavailable
	}

	if lab.State != LabTunnelConfigured || state.candidateGenerationContradicted || !p.info.valid() {
		return netip.AddrPort{}, errLabUncertain
	}

	helperID, fingerprint := v.Identity()
	if p.info.HelperID != helperID || p.info.RuntimeID != k.runtimeID || p.info.PublicKeySHA256 != fingerprint {
		return netip.AddrPort{}, errLabAuthorization
	}

	destination, ok := req.Intent.ProxyDestination()
	if !ok {
		return netip.AddrPort{}, errLabAuthorization
	}

	nonce := req.Capability.Claims.Nonce
	if nonce == p.info.EvidenceNonce || nonce == p.info.ReservationNonce || nonce == p.info.PreparationNonce {
		return netip.AddrPort{}, errLabAuthorization
	}

	return destination, nil
}

// A request for another binding never reaches a queue. A running keeper holds the lock, so joining
// it never takes the lock; without one, the lock is held at most by a short operation such as a
// monitor check, or by a keeper that another first request just started.
func (l *LabLifecycle) joinProxyPlane(ctx context.Context, r *proxyRequest, k proxyKeeper) (*proxyPlane, error) {
	if r == nil || r.req.Intent == nil {
		return nil, errLabInvalid
	}

	intent := *r.req.Intent
	deadline := time.Now().Add(proxyPreemptWait)

	releaseBinding, err := proxyRequestReleaseBinding(intent)
	if err != nil {
		return nil, err
	}

	// A new plane needs the profile's guard; joining a running one does not, since its keeper holds
	// the guard through each window.
	var releaseOperation func()

	tryLock := func() bool {
		release, acquired := l.tryLockProfileOperationMode(intent.ProfileID, profileOperationDataPlane)
		if acquired {
			releaseOperation = release
		}

		return acquired
	}

	for {
		if ctx.Err() != nil || r.ctx.Err() != nil {
			return nil, errLabBusy
		}

		// The fast path takes no lifecycle lock.
		if !l.safety.allowsAuthorization() {
			return nil, errLabAuthorization
		}

		// Without the lock, from one snapshot: the published plane's binding is immutable.
		if snapshot := l.tunnelStates.published.Load(); snapshot != nil {
			// A malformed copy: the locked path checks it against the map, and contains.
			if err := snapshot.validate(l.tunnelStates.slotLimit()); err != nil {
				if tryLock() {
					break
				}

				return nil, errLabUncertain
			}

			// Routed by the request's own profile, never to the first tunnel found.
			state := snapshot.byProfile[intent.ProfileID]
			if state == nil || state.namespace != intent.Namespace {
				return nil, errLabAuthorization
			}
			if state.doubleHop {
				return nil, errLabUnavailable
			}

			if plane := state.proxyPlane.Load(); plane != nil && plane.ctx.Err() == nil {
				if !plane.matchesProxyIntent(intent) || plane.uid != k.uid {
					return nil, errLabAuthorization
				}

				submitted, err := l.submitAuthorizedProxyRequest(state, plane, r, false)
				if err != nil {
					return nil, err
				}

				if submitted {
					return plane, nil
				}
			}
		}

		// This reservation's release is waiting for the lock: no new plane may take it first.
		if l.proxyReleases.waiting(releaseBinding) {
			return nil, errLabBusy
		}

		if tryLock() {
			break
		}

		if !time.Now().Before(deadline) {
			return nil, errLabBusy
		}

		timer := time.NewTimer(20 * time.Millisecond)

		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, errLabBusy
		case <-timer.C:
		}
	}

	state, plane, created, err := l.joinProxyPlaneLocked(ctx, r, k.uid)
	if created {
		// Register while holding the coordinator so Close cannot start waiting before this add.
		l.proxyKeepers.Add(1)
	}
	releaseOperation()

	// Started after the unlock, so its first window does not find the lock taken.
	if created {
		go func() {
			defer l.proxyKeepers.Done()
			l.runProxyPlane(state, plane, k)
		}()
	}

	return plane, err
}

// joinProxyPlaneLocked refuses any other binding before it touches a plane. The caller holds l.mu's
// read lock with the profile's guard.
func (l *LabLifecycle) joinProxyPlaneLocked(ctx context.Context, r *proxyRequest, uid uint32) (*profileTunnelState,
	*proxyPlane, bool, error) {
	if r == nil || r.req.Intent == nil || uid == 0 || uid == ^uint32(0) {
		return nil, nil, false, errLabInvalid
	}

	if ctx.Err() != nil || r.ctx.Err() != nil {
		return nil, nil, false, errLabBusy
	}

	if !l.safety.allowsAuthorization() {
		return nil, nil, false, errLabAuthorization
	}

	intent := *r.req.Intent

	if err := l.tunnelStates.validateLocked(); err != nil {
		return nil, nil, false, l.requestOwnershipContainmentLocked()
	}

	state, exists := l.tunnelStates.getLocked(intent.ProfileID)
	if !exists || state == nil {
		return nil, nil, false, errLabAuthorization
	}

	p := state.preparedLease
	if p == nil || !p.monitor.fresh(time.Now()) {
		return nil, nil, false, errLabAuthorization
	}

	lab, err := l.preparedOwnerLocked(state, p)
	if err != nil {
		return nil, nil, false, l.refusePreparedOwnerLocked(state, err)
	}
	// Route monitor provisioning does not grant application traffic.
	if state.doubleHop {
		return nil, nil, false, errLabUnavailable
	}

	if lab.State != LabTunnelConfigured || state.candidateGenerationContradicted || !p.info.valid() {
		return nil, nil, false, errLabUncertain
	}

	revocation, err := preparedRevocationIntent(p)
	if err != nil {
		return nil, nil, false, errLabUncertain
	}

	if !matchesProxyBinding(revocation, intent) {
		return nil, nil, false, errLabAuthorization
	}

	if l.proxyReleases.waiting(revocation) {
		return nil, nil, false, errLabBusy
	}

	if plane := state.proxyPlane.Load(); plane != nil {
		// A plane in this state always serves its lease.
		if !plane.matchesPreparedLease(p) || plane.uid != uid {
			return nil, nil, false, errLabUncertain
		}

		submitted, err := l.submitAuthorizedProxyRequest(state, plane, r, false)
		if err != nil {
			return nil, nil, false, err
		}

		if submitted {
			return state, plane, false, nil
		}

		// Ending.
		plane.close(errLabAuthorization)
	}

	plane := newProxyPlane(ctx, p.info.ProfileID, p.info.ReservationID)
	plane.uid = uid
	plane.revocationIntent = revocation

	// Published only once its binding is complete, and only while authorization still holds.
	submitted, err := l.submitAuthorizedProxyRequest(state, plane, r, true)
	if err != nil {
		plane.close(err)
		return nil, nil, false, err
	}

	if !submitted {
		plane.close(errLabBusy)
		return nil, nil, false, errLabBusy
	}

	return state, plane, true, nil
}

// runProxyPlane chains traffic windows while the plane has streams or requests. A window that the
// monitor or another operation refuses is tried again; any other failure ends every stream.
func (l *LabLifecycle) runProxyPlane(state *profileTunnelState, plane *proxyPlane, k proxyKeeper) {
	var failure error

	defer func() {
		plane.stopKeeper(failure)
		state.proxyPlane.CompareAndSwap(plane, nil)
	}()

	for plane.ctx.Err() == nil && !plane.retireIfIdle() {
		err := l.withProfileTrafficWindow(plane.parent, state, plane, k.uid, func(windowCtx context.Context) error {
			return l.holdProxyWindowLocked(windowCtx, state, plane, k)
		})

		if err != nil && !errors.Is(err, errLabBusy) {
			// A monitor fault has its own line; a window's did not.
			if errors.Is(err, errLabFaulted) || errors.Is(err, errLabUncertain) {
				logDetached("Traffic window fault: %v", err)
			}

			failure = err
			return
		}

		if plane.retireIfIdle() {
			return
		}

		timer := time.NewTimer(proxyWindowRetry)

		select {
		case <-plane.ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

// holdProxyWindowLocked returns at the hold, or early when the plane ends or has nothing left, and
// only after every dial it started has finished: no dial outlives its window. A dial admitted late
// may keep the window past the hold, never past its deadline. It never returns a stream's own
// failure, which would fault the tunnel.
func (l *LabLifecycle) holdProxyWindowLocked(windowCtx context.Context, state *profileTunnelState, plane *proxyPlane,
	k proxyKeeper) error {
	deadline, ok := windowCtx.Deadline()
	if !ok {
		return errLabUncertain
	}

	holdUntil := deadline.Add(-time.Second)
	if limit := time.Now().Add(proxyWindowHold); holdUntil.After(limit) {
		holdUntil = limit
	}

	acceptUntil := deadline.Add(-k.dialBudget)
	if acceptUntil.After(holdUntil) {
		acceptUntil = holdUntil
	}

	dialUntil := deadline.Add(-k.dialReserve)

	var dials sync.WaitGroup
	defer dials.Wait()

	hold := time.NewTimer(time.Until(holdUntil))
	defer hold.Stop()

	for {
		for plane.ctx.Err() == nil && windowCtx.Err() == nil && time.Now().Before(acceptUntil) {
			r := plane.next()
			if r == nil {
				break
			}

			if r.trace != nil {
				r.trace.Taken = dialtrace.Now()
				r.trace.WindowLeft = time.Until(deadline)
			}

			if r.ctx.Err() != nil || plane.ctx.Err() != nil {
				plane.finish(r, proxyAdmission{err: errLabBusy})
				continue
			}

			destination, err := l.authorizeProxyRequestLocked(state, plane, r.req, k)
			if err != nil {
				plane.finish(r, proxyAdmission{err: err})
				continue
			}

			dials.Add(1)

			go func() {
				defer dials.Done()
				plane.finish(r, dialProxyStream(windowCtx, dialUntil, plane, r, destination, k.dial))
			}()
		}

		select {
		case <-plane.ctx.Done():
			return nil
		case <-windowCtx.Done():
			return windowCtx.Err()
		case <-hold.C:
			return nil
		case <-plane.changed:
			if plane.idle() {
				return nil
			}
		}
	}
}

func dialProxyStream(windowCtx context.Context, dialUntil time.Time, plane *proxyPlane, r *proxyRequest,
	destination netip.AddrPort, dial ProxyDialer) proxyAdmission {
	dialCtx, cancelDial := context.WithDeadline(windowCtx, dialUntil)
	defer cancelDial()

	stopRequest := context.AfterFunc(r.ctx, cancelDial)
	defer stopRequest()

	stopPlane := context.AfterFunc(plane.ctx, cancelDial)
	defer stopPlane()

	// AfterFunc cancels an already ended context only later, in its own goroutine.
	if dialCtx.Err() != nil || r.ctx.Err() != nil || plane.ctx.Err() != nil {
		return proxyAdmission{err: errLabBusy}
	}

	ctx := dialCtx

	if r.trace != nil {
		r.trace.DialStart = dialtrace.Now()
		r.trace.DialBudget = time.Until(dialUntil)
		r.trace.InFlight = int(proxyDialsTraced.Add(1))
		ctx = dialtrace.With(dialCtx, r.trace)
	}

	target, err := dial(ctx, r.req.Intent.Namespace, destination)

	if r.trace != nil {
		r.trace.DialEnd = dialtrace.Now()
		proxyDialsTraced.Add(-1)
	}

	// A late dial publishes no stream once its window, request or plane has ended, or a socket once its
	// dial deadline passed: busy, which says nothing about the destination. A dial that failed only
	// by its own deadline is still the destination's answer.
	if windowCtx.Err() != nil || r.ctx.Err() != nil || plane.ctx.Err() != nil || (err == nil && dialCtx.Err() != nil) {
		if target != nil {
			_ = target.SetLinger(0)
			_ = target.Close()
		}

		return proxyAdmission{err: errLabBusy}
	}

	if err == nil && target == nil {
		err = errors.New("the dialer returned no connection")
	}

	// A refused destination is the client's answer, not a fault of the tunnel.
	if err != nil {
		if target != nil {
			_ = target.SetLinger(0)
			_ = target.Close()
		}

		logDetached("proxy stream: %v", err)

		return proxyAdmission{err: errLabUnavailable}
	}

	streamCtx, cancel := context.WithTimeout(plane.ctx, proxyStreamLifetime)
	stream := &proxyStreamState{ctx: streamCtx, cancel: cancel, client: r.conn, target: target}

	if !plane.add(r, stream) {
		// The request still needs its IPC connection to receive the refusal.
		cancel()
		_ = target.SetLinger(0)
		_ = target.Close()

		return proxyAdmission{err: errLabBusy}
	}

	return proxyAdmission{stream: stream}
}

// The socket outlives every window; its traffic pauses while the gate is closed (during a monitor
// check). It never dials again.
func (l *LabLifecycle) serveProxyStream(
	ctx context.Context,
	conn *net.UnixConn,
	req Request,
	v *helperauth.Verifier,
	runtimeID string,
	proxyUID uint32,
	dial ProxyDialer,
	takeConnection func() (func(), bool),
	traceDial bool,
) {
	var trace *dialtrace.Trace
	var checked *helperauth.Intent

	if traceDial {
		trace = &dialtrace.Trace{Arrived: dialtrace.Now()}
	}

	reply := func(ok bool, code string, bound netip.AddrPort) error {
		ack := ProxyStreamAck{Version: Version, Operation: helperauth.OpOpenProxyStream, OK: ok, Code: code}
		if ok {
			ack.BoundIPv4 = bound.Addr().String()
			ack.BoundPort = bound.Port()
		}

		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		err := WriteFrame(conn, ack)
		_ = conn.SetWriteDeadline(time.Time{})

		result := code
		if ok {
			result = "ok"
		}

		traceAnswered(trace, checked, result)

		return err
	}

	// The shape is checked before a slot is taken, and a refusal for capacity consumes nothing.
	if err := validateProxyRequest(req, v); err != nil {
		_ = reply(false, labCode(err), netip.AddrPort{})
		return
	}

	checked = req.Intent

	// Signed for this profile before it is charged to its share; Check consumes nothing, and the
	// consumption below checks again.
	if v.Check(*req.Capability, *req.Intent) != nil {
		_ = reply(false, CodeAuthorizationDenied, netip.AddrPort{})
		return
	}

	if trace != nil {
		trace.DestinationPort = req.Intent.DestinationPort
	}

	// The server's general connection slot, then the profile's share; the control plane's reserve is
	// never a stream's.
	releaseConnection, acquired := takeConnection()
	if !acquired {
		_ = reply(false, CodeLabBusy, netip.AddrPort{})
		return
	}
	defer releaseConnection()

	releaseSlot, acquired := l.proxySlots.tryAcquire(req.Intent.ProfileID, l.tunnelStates.slotLimit())
	if !acquired {
		_ = reply(false, CodeLabBusy, netip.AddrPort{})
		return
	}
	defer releaseSlot()

	if err := consumeProxyRequest(req, v); err != nil {
		_ = reply(false, labCode(err), netip.AddrPort{})
		return
	}

	// The request was read under the ordinary deadline; the stream owns its lifetime from here.
	_ = conn.SetDeadline(time.Time{})

	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()

	// Before the ack the client sends nothing: a read that returns means it left, and an abandoned
	// request must not dial.
	watching := make(chan struct{})

	go func() {
		defer close(watching)

		if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
			cancelRequest()
		}
	}()

	stopWatching := func() {
		_ = conn.SetReadDeadline(time.Now())
		<-watching
		_ = conn.SetReadDeadline(time.Time{})
	}

	r := &proxyRequest{ctx: requestCtx, req: req, conn: conn, result: make(chan proxyAdmission, 1), trace: trace}

	plane, err := l.joinProxyPlane(ctx, r, proxyKeeper{verifier: v, runtimeID: runtimeID, uid: proxyUID, dial: dial,
		dialBudget: proxyDialBudget, dialReserve: proxyDialReserve})
	if err != nil {
		stopWatching()
		_ = reply(false, labCode(err), netip.AddrPort{})

		return
	}

	admission := waitProxyAdmission(plane, r)
	stopWatching()

	if admission.err != nil {
		_ = reply(false, labCode(admission.err), netip.AddrPort{})
		return
	}

	stream := admission.stream

	defer func() {
		stream.close(true)
		plane.remove(stream)
	}()

	local, ok := stream.target.LocalAddr().(*net.TCPAddr)
	if requestCtx.Err() != nil || !ok {
		traceAnswered(trace, checked, "abandoned")
		return
	}

	if reply(true, "", local.AddrPort()) != nil {
		return
	}

	started := time.Now()
	result := relayProxy(stream)

	logDetached("proxy stream ended after %s: %s (up %d B, down %d B)", time.Since(started).Round(time.Second),
		proxyStreamEndReason(result), result.up, result.down)
}

func proxyStreamEndReason(r proxyRelayResult) string {
	switch {
	case r.cause != "":
		return r.cause
	case errors.Is(r.stopped, context.DeadlineExceeded):
		return "lifetime reached"
	case r.stopped != nil:
		return "streams closed"
	default:
		return "closed by both sides"
	}
}

// proxyRelayFailure names a relay error by direction and kind, without any address. Which socket
// failed is not reliable: a splice reports both through one of them.
func proxyRelayFailure(direction string, err error) string {
	switch {
	case errors.Is(err, syscall.ECONNRESET):
		return direction + ": connection reset"
	case errors.Is(err, syscall.EPIPE):
		return direction + ": broken pipe"
	case errors.Is(err, syscall.ETIMEDOUT):
		return direction + ": timed out"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return direction + ": unreachable"
	default:
		return direction + ": failed"
	}
}

// waitProxyAdmission waits for the keeper's answer. A request the keeper has not taken is withdrawn
// when it times out, its client leaves or the plane ends; a taken one is always answered, within its
// window.
func waitProxyAdmission(plane *proxyPlane, r *proxyRequest) proxyAdmission {
	deadline := time.Now().Add(proxyFirstWindowWait)

	timer := time.NewTimer(proxyFirstWindowWait)
	defer timer.Stop()

	var gaveUp error

	select {
	case a := <-r.result:
		return a
	case <-timer.C:
		gaveUp = errLabBusy
	case <-r.ctx.Done():
		gaveUp = errLabBusy
	case <-plane.ctx.Done():
		gaveUp = plane.failure(deadline)
	}

	if plane.withdraw(r) {
		return proxyAdmission{err: gaveUp}
	}

	return <-r.result
}

const (
	pollERR   = 0x8
	pollHUP   = 0x10
	pollRDHUP = 0x2000

	proxyHangupCheck = 250 * time.Millisecond
)

// peerHungUp reports whether the IPC peer closed its socket entirely, not only its write side: a
// Unix stream socket shows POLLHUP only once both directions are shut down.
func peerHungUp(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return true
	}

	hung := false

	if err := raw.Control(func(fd uintptr) {
		pfd := struct {
			fd              int32
			events, revents int16
		}{fd: int32(fd), events: pollRDHUP}

		var timeout syscall.Timespec

		n, _, errno := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&pfd)), 1,
			uintptr(unsafe.Pointer(&timeout)), 0, 0, 0)
		hung = errno == 0 && n == 1 && pfd.revents&(pollHUP|pollERR) != 0
	}); err != nil {
		return true
	}

	return hung
}

// watchPeerHangup ends the stream once the IPC peer is gone entirely, while the download still runs:
// otherwise a destination that neither sends nor reads would keep the stream and its slot. After
// the download it stops: the upload ends on its own.
func watchPeerHangup(ctx context.Context, cancel func(), client *net.UnixConn, downloaded *atomic.Bool) {
	tick := time.NewTicker(proxyHangupCheck)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}

		if downloaded.Load() {
			return
		}

		if peerHungUp(client) && !downloaded.Load() {
			cancel()
			return
		}
	}
}

type proxyRelayResult struct {
	up, down int64
	cause    string // what ended the stream first, if not both sides closing or its context
	stopped  error  // without a cause: the context's end from outside (lifetime or closed streams)
}

// relayProxy copies both directions and propagates half-closes; the stream ends when both are done
// or on the first error.
func relayProxy(stream *proxyStreamState) proxyRelayResult {
	ctx, client, target := stream.ctx, stream.client, stream.target
	stop := context.AfterFunc(ctx, func() { stream.close(true) })

	var (
		result proxyRelayResult
		first  sync.Once
	)

	// Only the first cause counts; errors from the sockets closed after it, or after the context
	// ended from outside, are its consequence.
	end := func(cause string) {
		if ctx.Err() == nil {
			first.Do(func() { result.cause = cause })
		}

		stream.cancel()
	}

	done := make(chan struct{}, 2)

	var downloaded atomic.Bool

	watched := make(chan struct{})

	go func() {
		defer close(watched)
		watchPeerHangup(ctx, func() { end("client gone") }, client, &downloaded)
	}()

	go func() {
		defer func() { done <- struct{}{} }()

		n, err := io.Copy(target, client)
		atomic.AddInt64(&result.up, n)

		if err != nil {
			end(proxyRelayFailure("upload", err))
			return
		}

		_ = target.CloseWrite()
	}()

	go func() {
		defer func() { done <- struct{}{} }()

		n, err := io.Copy(client, target)
		atomic.AddInt64(&result.down, n)

		if err != nil {
			end(proxyRelayFailure("download", err))
			return
		}

		// Set first: our own half-close plus the peer's shows the same hang-up as a full close.
		downloaded.Store(true)
		_ = client.CloseWrite()
	}()

	<-done
	<-done

	// Keep the stream in the plane until TCP acknowledges the final bytes and FIN. Removing the
	// last stream can close the gate, so a kernel-owned retransmit would no longer make progress.
	drained := drainProxyTarget(ctx, target)
	// Read before our own cancel, which ends the watcher; the result is read only once it is gone.
	stopped := ctx.Err()
	stop()
	stream.close(!drained || stopped != nil)
	<-watched

	if result.cause == "" {
		result.stopped = stopped
		if stopped == nil && !drained {
			result.cause = "destination close unconfirmed"
		}
	}

	return result
}

func drainProxyTarget(ctx context.Context, target *net.TCPConn) bool {
	raw, err := target.SyscallConn()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, proxyCloseDrain)
	defer cancel()
	tick := time.NewTicker(proxyClosePoll)
	defer tick.Stop()

	for ctx.Err() == nil {
		var pending int32
		var errno syscall.Errno
		err := raw.Control(func(fd uintptr) {
			_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCOUTQ, uintptr(unsafe.Pointer(&pending)))
		})
		if err != nil || errno != 0 || pending == 0 {
			return err == nil && errno == 0
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
	return false
}
