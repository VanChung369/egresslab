package labops

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
	"github.com/VanChung369/egresslab/services/controller/internal/socks5"
)

const (
	ProxySetupTimeout = 30 * time.Second

	// Up to proxyMaxClients clients are served at once, as many as the helper admits streams per
	// runtime; a few more wait briefly for a slot, and the rest are refused.
	proxyMaxClients = 32
	proxySlotWait   = 10 * time.Second
	proxyMaxWaiting = 32

	// A temporary accept failure, out of descriptors say, is retried as net/http does, the gap doubling.
	proxyAcceptRetryFirst = 5 * time.Millisecond
	proxyAcceptRetryMax   = time.Second
)

var ErrRouteRecovering = errors.New("the route is being recovered")

func ValidProxyPort(raw string) bool {
	port, err := strconv.ParseUint(raw, 10, 16)

	return err == nil && port >= control.MinProxyPort && port <= control.MaxProxyPort &&
		strconv.FormatUint(port, 10) == raw
}

// ProxyRoute's guard must hold after the mint and before the capability is sent. Its DNS answers live
// and end with it.
type ProxyRoute struct {
	ReservationID          string
	IdentIPv4              string
	Guard                  func() error
	DNS                    *socks5.DNSCache
	MinimumHelperInterface int

	// Clients are the clients being served on this route, so a recovery can end them and wait.
	Clients *RouteClients
}

// Once RouteClients is closed, none joins; ending them cancels those that joined.
type RouteClients struct {
	mu     sync.Mutex
	count  int64
	closed bool
	ended  context.Context
	end    context.CancelFunc
}

func NewRouteClients() *RouteClients {
	ended, end := context.WithCancel(context.Background())

	return &RouteClients{ended: ended, end: end}
}

// Join's context also ends with the route's clients; leave uncounts the client.
func (c *RouteClients) Join(ctx context.Context) (context.Context, func(), bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, nil, false
	}

	c.count++

	client, cancel := context.WithCancel(ctx)
	unlink := context.AfterFunc(c.ended, cancel)

	return client, func() {
		unlink()
		cancel()

		c.mu.Lock()
		c.count--
		c.mu.Unlock()
	}, true
}

// Close admits no new client; those that joined go on.
func (c *RouteClients) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
}

func (c *RouteClients) End() {
	c.Close()
	c.end()
}

func (c *RouteClients) Count() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.count
}

// WaitIdle waits for the clients admitted before Close or End to leave the route.
func (c *RouteClients) WaitIdle(ctx context.Context) error {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for c.Count() != 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
	return nil
}

// ProxyMetrics counts on this side of the tunnel, the resolver's DNS streams included.
type ProxyMetrics struct {
	active, accepted, failed, sent, received atomic.Int64
}

type ProxyMetricsView struct {
	ActiveConnections int64 `json:"active_connections"`
	Accepted          int64 `json:"accepted"`
	Failures          int64 `json:"failures"`
	BytesSent         int64 `json:"bytes_sent"`
	BytesReceived     int64 `json:"bytes_received"`
}

func (m *ProxyMetrics) View() ProxyMetricsView {
	return ProxyMetricsView{ActiveConnections: m.active.Load(), Accepted: m.accepted.Load(), Failures: m.failed.Load(),
		BytesSent: m.sent.Load(), BytesReceived: m.received.Load()}
}

type countedStream struct {
	socks5.Stream
	metrics *ProxyMetrics
}

func (c countedStream) Read(p []byte) (int, error) {
	n, err := c.Stream.Read(p)
	c.metrics.received.Add(int64(n))

	return n, err
}

func (c countedStream) Write(p []byte) (int, error) {
	n, err := c.Stream.Write(p)
	c.metrics.sent.Add(int64(n))

	return n, err
}

// endingStream says when the runtime ended a stream; the relay and the resolver read it.
type endingStream interface {
	socks5.Stream
	Done() <-chan struct{}
	ReadEndedByFin() bool
	Exited() <-chan struct{}
}

type countedEndingStream struct {
	countedStream
	ending endingStream
}

func (c countedEndingStream) Done() <-chan struct{}   { return c.ending.Done() }
func (c countedEndingStream) ReadEndedByFin() bool    { return c.ending.ReadEndedByFin() }
func (c countedEndingStream) Exited() <-chan struct{} { return c.ending.Exited() }

// countStream counts stream's bytes and keeps what the relay reads of its end.
func countStream(stream socks5.Stream, metrics *ProxyMetrics) socks5.Stream {
	counted := countedStream{Stream: stream, metrics: metrics}

	if ending, ok := stream.(endingStream); ok {
		return countedEndingStream{countedStream: counted, ending: ending}
	}

	return counted
}

// TrustedRuntime reads the trust record again on every call.
func (s *Session) TrustedRuntime() (control.TrustedRuntime, error) {
	state, err := control.LoadRuntimeState(s.DataDir)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	rt, exists := state.RuntimeFor(s.Provider.Kind(), s.Provider.Target())
	if !exists {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "selected runtime is not trusted")
	}

	return rt, nil
}

type tcpAcceptor interface {
	AcceptTCP() (*net.TCPConn, error)
	Addr() net.Addr
	Close() error
}

// ProxyListener is a bound listener on 127.0.0.1: nothing is accepted before Serve.
type ProxyListener struct {
	listener    tcpAcceptor
	serveConn   func(ctx context.Context, conn *net.TCPConn, username, password string, dial socks5.DialFunc, resolve socks5.ResolveFunc) error
	credentials control.EndpointCredentials
	first       string
	handlers    func(current *ProxyRoute) (socks5.DialFunc, socks5.ResolveFunc)
	route       func() *ProxyRoute
	metrics     *ProxyMetrics
}

// ListenProxy authorizes every CONNECT on its own: the runtime's current helper epoch, a fresh signed
// capability for that one destination, and the helper's prepared lease and monitoring health. It
// changes no global readiness and opens nothing on the LAN.
func (s *Session) ListenProxy(port int, protocol string, credentials func() (control.EndpointCredentials, error),
	authority *control.ReservationAuthority, keys control.LabSigner, route func() *ProxyRoute) (*ProxyListener, error) {
	serveConn := socks5.ServeConnWithResolver
	serveWithoutAuthentication := socks5.ServeLocalConnWithoutAuthentication

	switch protocol {
	case control.ProxyProtocolSOCKS5:
	case control.ProxyProtocolHTTPConnect:
		serveConn = socks5.ServeHTTPConnect
		serveWithoutAuthentication = socks5.ServeLocalHTTPConnectWithoutAuthentication
	default:
		return nil, errors.New("unsupported proxy protocol")
	}

	first := route()
	if first == nil {
		return nil, ErrRouteRecovering
	}

	trusted := s.TrustedRuntime

	if _, err := trusted(); err != nil {
		return nil, err
	}

	transport := s.Provider.Transport()

	streams, ok := transport.(labruntime.ProxyStreamTransport)
	if !ok {
		return nil, labruntime.Errorf(labruntime.CodeOperationDisabled, "runtime has no proxy stream transport")
	}

	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP(control.EndpointListenHost), Port: port})
	if err != nil {
		return nil, err
	}

	served, err := credentials()
	if err != nil {
		_ = listener.Close()
		return nil, err
	}

	if served.NoAuthentication {
		serveConn = func(ctx context.Context, conn *net.TCPConn, _, _ string, dial socks5.DialFunc, resolve socks5.ResolveFunc) error {
			return serveWithoutAuthentication(ctx, conn, dial, resolve)
		}
	} else if served.Username == "" || served.Password == "" {
		_ = listener.Close()
		return nil, errors.New("listener credentials are missing")
	}

	now := s.Now
	metrics := &ProxyMetrics{}

	// A client is served on the route it found when it connected, for its DNS and its CONNECT: a
	// recovery meanwhile never mixes the old route with the new one. Without a route, both refuse.
	handlers := func(current *ProxyRoute) (socks5.DialFunc, socks5.ResolveFunc) {
		dial := func(ctx context.Context, destination netip.AddrPort) (socks5.Stream, error) {
			if current == nil {
				return nil, errors.Join(socks5.ErrNotAllowed, ErrRouteRecovering)
			}

			// The trust record is read again for every CONNECT: untrust-runtime stops new streams.
			rt, err := trusted()
			if err != nil {
				return nil, err
			}

			// Bounded setup; the stream itself lives on ctx.
			setup, cancel := context.WithTimeout(ctx, ProxySetupTimeout)
			defer cancel()

			helper, err := transport.HelperInfo(setup)
			if err != nil {
				return nil, err
			}
			if helper.Interface < current.MinimumHelperInterface {
				return nil, labruntime.Errorf(labruntime.CodeOperationDisabled, "helper does not support the selected route traffic")
			}

			capability, err := authority.MintProxyStream(current.ReservationID, destination, keys, rt, helper, now())
			if err != nil {
				if errors.Is(err, control.ErrProxyDestinationNotAllowed) {
					return nil, socks5.ErrNotAllowed
				}

				if errors.Is(err, control.ErrReservationReleaseInvalid) || errors.Is(err, control.ErrReservationNotFound) {
					return nil, errors.Join(socks5.ErrNotAllowed, err)
				}

				return nil, err
			}

			// The last check before the capability leaves the controller; a refused one is discarded.
			if current.Guard != nil {
				if err := current.Guard(); err != nil {
					return nil, errors.Join(socks5.ErrNotAllowed, err)
				}
			}

			stream, err := streams.OpenProxyStream(ctx, capability)
			if err != nil {
				return nil, err
			}

			return countStream(stream, metrics), nil
		}

		// DNS goes through dial too: the same trust, reservation, binding and signed capability checks.
		// Answers the mint would refuse (the probe sources, say) are skipped; the port is checked before
		// resolution and again by the mint. The route's clients share its answers; a recovery's new
		// route starts with none.
		var cache *socks5.DNSCache
		if current != nil {
			cache = current.DNS
		}

		accept := func(ip netip.Addr) bool {
			return current != nil && control.ValidLabProxyDestination(netip.AddrPortFrom(ip, 443), current.IdentIPv4)
		}

		var resolve socks5.ResolveFunc
		if s.DoHRoots != nil {
			resolve = socks5.NewCachingResolverWithRoots(dial, s.DoHRoots, accept, cache)
		} else {
			resolve = socks5.NewCachingResolver(dial, accept, cache)
		}

		// The helper answers a destination it could not reach with RUNTIME_UNAVAILABLE. A runtime that
		// failed before the helper answered, LAB_BUSY and refusals say nothing about the address.
		return socks5.ForgetUnreachable(dial, resolve, cache, accept, func(err error) bool {
			return errors.Is(err, labruntime.ErrHelperRefusedStream) &&
				labruntime.ErrorCode(err) == labruntime.CodeRuntimeUnavailable
		})
	}

	return &ProxyListener{listener: listener, serveConn: serveConn, credentials: served, first: first.ReservationID,
		handlers: handlers, route: route, metrics: metrics}, nil
}

func (p *ProxyListener) Addr() string { return p.listener.Addr().String() }

func (p *ProxyListener) Credentials() control.EndpointCredentials { return p.credentials }

// ReservationID is the hold of the route found when the port was bound.
func (p *ProxyListener) ReservationID() string { return p.first }

func (p *ProxyListener) Close() error { return p.listener.Close() }

func (p *ProxyListener) Metrics() ProxyMetricsView { return p.metrics.View() }

// Serve serves up to proxyMaxClients clients at once until ctx ends (nil) or the listener fails (its
// error), and closes the listener. clientError, if set, learns why a client ended with an error.
func (p *ProxyListener) Serve(ctx context.Context, clientError func(error)) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	listener := p.listener
	defer listener.Close()

	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()

	slot := make(chan struct{}, proxyMaxClients)
	waiting := make(chan struct{}, proxyMaxWaiting)

	var clients sync.WaitGroup

	// A listener failure cancels the clients before waiting for them.
	defer func() {
		stop()
		clients.Wait()
	}()

	username, password := p.credentials.Username, p.credentials.Password
	var retry time.Duration

	for {
		conn, err := listener.AcceptTCP()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			var failure net.Error
			if !errors.As(err, &failure) || !failure.Temporary() {
				return err
			}

			retry = min(max(2*retry, proxyAcceptRetryFirst), proxyAcceptRetryMax)
			if sleep(ctx, retry) != nil {
				return nil
			}

			continue
		}

		retry = 0
		p.metrics.accepted.Add(1)

		select {
		case waiting <- struct{}{}:
		default:
			p.metrics.failed.Add(1)
			_ = conn.Close()

			continue
		}

		clients.Add(1)

		go func() {
			defer clients.Done()

			timer := time.NewTimer(proxySlotWait)
			defer timer.Stop()

			select {
			case slot <- struct{}{}:
				<-waiting
			case <-timer.C:
				<-waiting
				p.metrics.failed.Add(1)
				_ = conn.Close()

				return
			case <-ctx.Done():
				<-waiting
				_ = conn.Close()

				return
			}

			defer func() { <-slot }()

			p.metrics.active.Add(1)
			defer p.metrics.active.Add(-1)

			// A route closed between the read and the join is refused, as a suspended one: a client
			// counted on it is one its recovery waits for and ends.
			clientCtx := ctx

			current := p.route()
			if current != nil && current.Clients != nil {
				joined, leave, ok := current.Clients.Join(ctx)
				if ok {
					clientCtx = joined
					defer leave()
				} else {
					current = nil
				}
			}

			dial, resolve := p.handlers(current)

			if err := p.serveConn(clientCtx, conn, username, password, dial, resolve); err != nil {
				p.metrics.failed.Add(1)

				if clientError != nil {
					clientError(err)
				}
			}
		}()
	}
}
