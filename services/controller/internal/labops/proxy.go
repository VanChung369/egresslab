package labops

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"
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
)

var ErrRouteRecovering = errors.New("the route is being recovered")

func ValidProxyPort(raw string) bool {
	port, err := strconv.ParseUint(raw, 10, 16)

	return err == nil && port >= 1024 && strconv.FormatUint(port, 10) == raw
}

// ProxyRoute is what one CONNECT is minted for: the hold, its ident pin for the resolver's answers,
// and the guard that must hold after the mint and before the capability is sent. Its DNS answers
// live and end with it.
type ProxyRoute struct {
	ReservationID string
	IdentIPv4     string
	Guard         func() error
	DNS           *socks5.DNSCache
}

// TrustedRuntime is the trust record of the session's runtime, read again on every call.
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

// ProxyListener is a bound listener on 127.0.0.1: nothing is accepted before Serve.
type ProxyListener struct {
	listener    *net.TCPListener
	serveConn   func(ctx context.Context, conn *net.TCPConn, username, password string, dial socks5.DialFunc, resolve socks5.ResolveFunc) error
	credentials control.EndpointCredentials
	first       string
	handlers    func(current *ProxyRoute) (socks5.DialFunc, socks5.ResolveFunc)
	route       func() *ProxyRoute
}

// ListenProxy binds the port for protocol, once the route, the trust record and the runtime's stream
// transport are there. Every CONNECT is authorized on its own: the runtime's current helper epoch, a
// fresh signed capability for that one destination, and the helper's prepared lease and monitoring
// health. It changes no global readiness and opens nothing on the LAN.
func (s *Session) ListenProxy(port int, protocol string, credentials func() (control.EndpointCredentials, error),
	authority *control.ReservationAuthority, keys control.LabSigner, route func() *ProxyRoute) (*ProxyListener, error) {
	serveConn := socks5.ServeConnWithResolver

	switch protocol {
	case "socks5":
	case "http-connect":
		serveConn = socks5.ServeHTTPConnect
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

	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		return nil, err
	}

	served, err := credentials()
	if err != nil {
		_ = listener.Close()
		return nil, err
	}

	if served.Username == "" || served.Password == "" {
		_ = listener.Close()
		return nil, errors.New("listener credentials are missing")
	}

	now := s.Now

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

			return streams.OpenProxyStream(ctx, capability)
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

		resolve := socks5.NewCachingResolver(dial, accept, cache)

		// The helper answers a destination it could not reach with RUNTIME_UNAVAILABLE. A runtime that
		// failed before the helper answered, LAB_BUSY and refusals say nothing about the address.
		return socks5.ForgetUnreachable(dial, resolve, cache, accept, func(err error) bool {
			return errors.Is(err, labruntime.ErrHelperRefusedStream) &&
				labruntime.ErrorCode(err) == labruntime.CodeRuntimeUnavailable
		})
	}

	return &ProxyListener{listener: listener, serveConn: serveConn, credentials: served, first: first.ReservationID,
		handlers: handlers, route: route}, nil
}

func (p *ProxyListener) Addr() string { return p.listener.Addr().String() }

func (p *ProxyListener) Credentials() control.EndpointCredentials { return p.credentials }

// ReservationID is the hold of the route found when the port was bound.
func (p *ProxyListener) ReservationID() string { return p.first }

func (p *ProxyListener) Close() error { return p.listener.Close() }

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

	for {
		conn, err := listener.AcceptTCP()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			return err
		}

		select {
		case waiting <- struct{}{}:
		default:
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
				_ = conn.Close()

				return
			case <-ctx.Done():
				<-waiting
				_ = conn.Close()

				return
			}

			defer func() { <-slot }()

			dial, resolve := p.handlers(p.route())

			if err := p.serveConn(ctx, conn, username, password, dial, resolve); err != nil && clientError != nil {
				clientError(err)
			}
		}()
	}
}
