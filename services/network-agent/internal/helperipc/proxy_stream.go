package helperipc

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/dialtrace"
	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

const (
	// proxyStreamLifetime bounds one stream; it is not the lifetime of any traffic permission.
	proxyStreamLifetime = 24 * time.Hour

	// proxyPreemptWait bounds how long a release waits for the streams to leave their traffic
	// window, and a first stream for a short monitor check.
	proxyPreemptWait = 5 * time.Second

	// maxProxyStreams counts admitted and waiting streams together. Each keeps one of the server's
	// general connection slots for its lifetime; the control plane has a reserve of its own.
	maxProxyStreams = 32
)

// ProxyStreamAck answers an OpenProxyStreamV1 request on the same connection, before any stream
// byte. After a successful ack the connection carries only raw TCP bytes.
type ProxyStreamAck struct {
	Version   int    `json:"version"`
	Operation string `json:"operation"`
	OK        bool   `json:"ok"`
	Code      string `json:"code,omitempty"`

	BoundIPv4 string `json:"bound_ipv4,omitempty"`
	BoundPort uint16 `json:"bound_port,omitempty"`
}

func (a *ProxyStreamAck) valid() bool {
	if a == nil || a.Version != Version || a.Operation != helperauth.OpOpenProxyStream {
		return false
	}

	if !a.OK {
		return knownCodes[a.Code] && a.BoundIPv4 == "" && a.BoundPort == 0
	}

	ip, err := netip.ParseAddr(a.BoundIPv4)

	return a.Code == "" && err == nil && ip.Is4() && ip.String() == a.BoundIPv4 && a.BoundPort != 0
}

// proxyStreamState is one admitted stream: the client connection and the handed-off TCP socket. It
// ends with its context.
type proxyStreamState struct {
	ctx    context.Context
	cancel context.CancelFunc

	client *net.UnixConn
	target *net.TCPConn
}

func (s *proxyStreamState) close() {
	s.cancel()
	_ = s.client.Close()
	_ = s.target.Close()
}

// proxyRequest is a checked stream request, its capability not yet consumed, waiting for a window.
type proxyRequest struct {
	ctx    context.Context // ends when its client leaves
	req    Request
	conn   *net.UnixConn
	result chan proxyAdmission
	trace  *dialtrace.Trace // nil unless -trace-proxy-dial

	taken bool // under the plane's mu
}

type proxyAdmission struct {
	stream *proxyStreamState
	err    error
}

// proxyPlane carries every stream of the prepared reservation through one chain of traffic windows.
// Its keeper holds the windows while any stream or request remains and admits and dials new
// requests inside them; streams only relay.
type proxyPlane struct {
	profileID     string
	reservationID string
	uid           uint32 // the proxy user, from the helper's own configuration

	revocationIntent helperauth.Intent // the release that may preempt it; set before it is published

	// Windows open on parent, the server's context: ending the plane never fails a window.
	parent context.Context
	ctx    context.Context
	cancel context.CancelFunc

	changed chan struct{}

	mu        sync.Mutex
	closing   bool
	err       error // why the plane was closed
	keeperErr error // why its keeper stopped; it outranks err
	queue     []*proxyRequest
	inflight  int
	streams   map[*proxyStreamState]struct{}

	closeOnce  sync.Once
	closed     chan struct{} // every stream's sockets are closed
	keeperDone chan struct{}
}

func newProxyPlane(parent context.Context, profileID, reservationID string) *proxyPlane {
	ctx, cancel := context.WithCancel(parent)

	return &proxyPlane{
		profileID:     profileID,
		reservationID: reservationID,
		parent:        parent,
		ctx:           ctx,
		cancel:        cancel,
		changed:       make(chan struct{}, 1),
		streams:       make(map[*proxyStreamState]struct{}),
		closed:        make(chan struct{}),
		keeperDone:    make(chan struct{}),
	}
}

func (p *proxyPlane) notify() {
	select {
	case p.changed <- struct{}{}:
	default:
	}
}

// submit queues r unless the plane is ending.
func (p *proxyPlane) submit(r *proxyRequest) bool {
	p.mu.Lock()

	if p.closing || p.ctx.Err() != nil {
		p.mu.Unlock()
		return false
	}

	if r.trace != nil {
		r.trace.Queued = dialtrace.Now()
	}

	p.queue = append(p.queue, r)
	p.mu.Unlock()

	p.notify()

	return true
}

// next claims the oldest waiting request for the keeper.
func (p *proxyPlane) next() *proxyRequest {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.queue) == 0 {
		return nil
	}

	r := p.queue[0]
	p.queue = slices.Delete(p.queue, 0, 1)
	r.taken = true
	p.inflight++

	return r
}

// withdraw gives r up unless the keeper has claimed it; a claimed request always gets its result.
func (p *proxyPlane) withdraw(r *proxyRequest) bool {
	p.mu.Lock()

	if r.taken {
		p.mu.Unlock()
		return false
	}

	p.queue = slices.DeleteFunc(p.queue, func(q *proxyRequest) bool { return q == r })
	p.mu.Unlock()

	p.notify()

	return true
}

func (p *proxyPlane) finish(r *proxyRequest, a proxyAdmission) {
	p.mu.Lock()
	p.inflight--
	p.mu.Unlock()

	r.result <- a
	p.notify()
}

// add registers an admitted stream; false once the plane is ending or its client has left.
func (p *proxyPlane) add(r *proxyRequest, s *proxyStreamState) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closing || p.ctx.Err() != nil || r.ctx.Err() != nil {
		return false
	}

	p.streams[s] = struct{}{}

	return true
}

func (p *proxyPlane) remove(s *proxyStreamState) {
	p.mu.Lock()
	delete(p.streams, s)
	p.mu.Unlock()

	p.notify()
}

func (p *proxyPlane) idleLocked() bool {
	return len(p.streams) == 0 && p.inflight == 0 && len(p.queue) == 0
}

func (p *proxyPlane) idle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.idleLocked()
}

// streaming: the plane is not ending and relays at least one admitted stream.
func (p *proxyPlane) streaming() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return !p.closing && p.ctx.Err() == nil && len(p.streams) > 0
}

// needsTrafficWindow: the plane is not ending and has a stream, a dial in flight or a request waiting
// for a window.
func (p *proxyPlane) needsTrafficWindow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return !p.closing && p.ctx.Err() == nil && !p.idleLocked()
}

// retireIfIdle ends the plane when nothing is left; nothing can be queued on it afterwards.
func (p *proxyPlane) retireIfIdle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.idleLocked() {
		return false
	}

	p.closing = true

	return true
}

// close ends every stream; waiting requests see the plane's context end. Every caller returns only
// once the sockets are closed, whichever caller closed them.
func (p *proxyPlane) close(err error) {
	p.mu.Lock()
	p.closing = true

	if p.err == nil {
		p.err = err
	}
	p.mu.Unlock()

	p.closeOnce.Do(func() {
		p.cancel()

		p.mu.Lock()
		streams := p.streams
		p.streams = make(map[*proxyStreamState]struct{})
		p.mu.Unlock()

		for s := range streams {
			s.close()
		}

		close(p.closed)
	})

	<-p.closed
}

// stopKeeper ends the plane with the keeper's own reason.
func (p *proxyPlane) stopKeeper(err error) {
	p.mu.Lock()
	p.keeperErr = err
	p.mu.Unlock()

	p.close(err)
	close(p.keeperDone)
}

// failure reports why the plane ended. A window that failed closes the plane through the lifecycle
// before its keeper can tell why, and the tunnel's cleanup may take long, so it waits for the keeper
// until deadline; a keeper still stopping then is an uncertain outcome.
func (p *proxyPlane) failure(deadline time.Time) error {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	select {
	case <-p.keeperDone:
	case <-timer.C:
		return errLabUncertain
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	switch {
	case p.keeperErr != nil:
		return p.keeperErr
	case p.err != nil:
		return p.err
	default:
		return errLabBusy
	}
}

// preparedRevocationIntent is the release that ends prepared lease p.
func preparedRevocationIntent(p *preparedEgressLease) (helperauth.Intent, error) {
	if p == nil {
		return helperauth.Intent{}, errLabUncertain
	}

	binding, err := prepareLeaseIntent(p.info.CandidateInfo, p.info.AuthorityID, p.info.ReservationID)
	if err != nil {
		return helperauth.Intent{}, err
	}

	return helperauth.NewRevokeEgressLeaseIntent(binding)
}

// matchesPreparedLease: the plane serves exactly lease, generation included.
func (p *proxyPlane) matchesPreparedLease(lease *preparedEgressLease) bool {
	if p == nil || lease == nil || p.profileID != lease.info.ProfileID || p.reservationID != lease.info.ReservationID {
		return false
	}

	expected, err := preparedRevocationIntent(lease)

	return err == nil && p.revocationIntent == expected
}

// matchesProxyBinding: requested is a stream of exactly the reservation that revocation releases.
// Both carry the whole generation-bound binding; they differ only in operation and destination.
func matchesProxyBinding(revocation, requested helperauth.Intent) bool {
	if revocation.Operation != helperauth.OpRevokeEgressLease {
		return false
	}

	destination, ok := requested.ProxyDestination()
	if !ok {
		return false
	}

	binding := revocation
	binding.Operation = helperauth.OpPrepareEgressLease

	expected, err := helperauth.NewOpenProxyStreamIntent(binding, destination)

	return err == nil && expected == requested
}

// matchesProxyIntent reads only the plane's immutable binding, so it needs no lock.
func (p *proxyPlane) matchesProxyIntent(intent helperauth.Intent) bool {
	return p != nil && p.profileID == intent.ProfileID && p.reservationID == intent.ReservationID &&
		matchesProxyBinding(p.revocationIntent, intent)
}

// lockPreemptingProxyStreams takes the lifecycle lock for a release, and returns what unlocks it,
// or nil. A checked release holds a barrier for its own binding until the unlock, and cancels only
// the plane with that binding; others only wait for a gap between their keeper's windows.
func (l *LabLifecycle) lockPreemptingProxyStreams(ctx context.Context, intent helperauth.Intent, authorized bool) func() {
	if !authorized {
		if release, acquired := l.tryLockProfileOperationMode(intent.ProfileID, profileOperationLease); acquired {
			return release
		}

		return nil
	}

	endBarrier := l.proxyReleases.begin(intent)
	acquired := false

	defer func() {
		if !acquired {
			endBarrier()
		}
	}()

	deadline := time.NewTimer(proxyPreemptWait)
	defer deadline.Stop()

	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()

	for {
		if ctx.Err() != nil || l.safety.isClosed() {
			return nil
		}

		// The guard is not kept through the wait: it is given back when l.mu is busy. Shared: other
		// profiles' operations do not hold a release back.
		if release, ok := l.tryLockProfileOperationMode(intent.ProfileID, profileOperationLease); ok {
			acquired = true

			return func() {
				release()
				endBarrier()
			}
		}

		if state := l.tunnelStates.lookupPublished(intent.ProfileID); state != nil &&
			state.tunnelProfile == intent.ProfileID && state.namespace == intent.Namespace {
			if plane := state.proxyPlane.Load(); plane != nil && plane.revocationIntent == intent {
				plane.cancel()
			}
		}

		select {
		case <-ctx.Done():
			return nil
		case <-deadline.C:
			return nil
		case <-tick.C:
		}
	}
}
