package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
	"github.com/VanChung369/egresslab/services/controller/internal/socks5"
)

const (
	proxySetupTimeout = 30 * time.Second

	// Up to socksMaxClients clients are served at once, as many as the helper admits streams per
	// runtime; a few more wait briefly for a slot, and the rest are refused.
	socksMaxClients = 32
	socksSlotWait   = 10 * time.Second
	socksMaxWaiting = 32
)

func validSocksPort(raw string) bool {
	port, err := strconv.ParseUint(raw, 10, 16)

	return err == nil && port >= 1024 && strconv.FormatUint(port, 10) == raw
}

func randomToken(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	return hex.EncodeToString(raw), nil
}

// serveSocks serves SOCKS5 on 127.0.0.1 only, up to socksMaxClients clients at once, in the
// foreground until interrupted. Every CONNECT is authorized on its own: the runtime's current helper epoch, a fresh
// signed capability for that one destination, and the helper's prepared lease and monitoring health.
// It changes no global readiness and opens nothing on the LAN.
func (s *session) serveSocks(reservationID, portArg string) error {
	authority, keys, err := s.openReservationAuthority()
	if err != nil {
		return err
	}

	hold, err := authority.Lookup(reservationID)
	if err != nil {
		return reservationCommandError(err)
	}

	// As serve-endpoint reads its endpoint: a profile deleted from the controller gets no new stream.
	guard := func() error {
		_, err := loadProfile(s.dataDir, hold.Owner.ProfileID)
		return err
	}

	if err := guard(); err != nil {
		return err
	}

	// As serve-endpoint: no helper call reaches an untrusted runtime, and only the hold's own helper is
	// asked for its lease.
	if _, err := s.trustedRuntime(); err != nil {
		return err
	}

	parent := s.ctx
	if parent == nil {
		parent = context.Background()
	}

	if err := s.requirePreparingHelper(parent, hold.Owner, hold.PublicKeySHA256); err != nil {
		return err
	}

	if err := s.requirePreparedLease(hold.Owner.ProfileID, hold.Owner.Namespace, hold.ID, authority.Info().ID,
		false); err != nil {
		return err
	}

	route := &proxyRoute{reservationID: reservationID, identIPv4: hold.IdentIPv4, guard: guard, dns: socks5.NewDNSCache()}

	// An ad hoc listener has no endpoint to keep credentials for: new ones on every start.
	credentials := func() (control.EndpointCredentials, error) {
		var fresh control.EndpointCredentials

		var err error
		if fresh.Username, err = randomToken(8); err != nil {
			return control.EndpointCredentials{}, err
		}

		fresh.Password, err = randomToken(16)

		return fresh, err
	}

	return s.serveProxy(portArg, "socks5", credentials, authority, keys, func() *proxyRoute { return route })
}

func (s *session) trustedRuntime() (control.TrustedRuntime, error) {
	state, err := control.LoadRuntimeState(s.dataDir)
	if err != nil {
		return control.TrustedRuntime{}, err
	}

	rt, exists := state.RuntimeFor(s.provider.Kind(), s.provider.Target())
	if !exists {
		return control.TrustedRuntime{}, labruntime.Errorf(labruntime.CodeRuntimeUntrusted, "selected runtime is not trusted")
	}

	return rt, nil
}

// proxyRoute is what one CONNECT is minted for: the hold, its ident pin for the resolver's answers,
// and the guard that must hold after the mint and before the capability is sent. Its DNS answers
// live and end with it.
type proxyRoute struct {
	reservationID string
	identIPv4     string
	guard         func() error
	dns           *socks5.DNSCache
}

// errRouteRecovering refuses a CONNECT while an automatic recovery replaces the route.
var errRouteRecovering = errors.New("the route is being recovered")

// serveProxy serves protocol (socks5 or http-connect) and reads route once per CONNECT; nil refuses
// it. The first route is the one printed at start. The credentials are read once the port is bound,
// so that a rotation finished before then is the one served.
func (s *session) serveProxy(portArg, protocol string, credentials func() (control.EndpointCredentials, error),
	authority *control.ReservationAuthority, keys control.LabSigner, route func() *proxyRoute) error {
	serveConn := socks5.ServeConnWithResolver

	switch protocol {
	case "socks5":
	case "http-connect":
		serveConn = socks5.ServeHTTPConnect
	default:
		return errors.New("unsupported proxy protocol")
	}

	port, _ := strconv.ParseUint(portArg, 10, 16)

	first := route()
	if first == nil {
		return errRouteRecovering
	}

	trusted := s.trustedRuntime

	if _, err := trusted(); err != nil {
		return err
	}

	transport := s.provider.Transport()

	streams, ok := transport.(labruntime.ProxyStreamTransport)
	if !ok {
		return labruntime.Errorf(labruntime.CodeOperationDisabled, "runtime has no proxy stream transport")
	}

	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
	if err != nil {
		return err
	}
	defer listener.Close()

	served, err := credentials()
	if err != nil {
		return err
	}

	if served.Username == "" || served.Password == "" {
		return errors.New("listener credentials are missing")
	}

	username, password := served.Username, served.Password

	parent := s.ctx
	if parent == nil {
		parent = context.Background()
	}

	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()

	if err := s.print(struct {
		Listen        string `json:"listen"`
		Protocol      string `json:"protocol"`
		Username      string `json:"username"`
		Password      string `json:"password"`
		ReservationID string `json:"reservation_id"`
		NetworkReady  bool   `json:"network_ready"`
	}{listener.Addr().String(), protocol, username, password, first.reservationID, false}); err != nil {
		return err
	}

	// A client is served on the route it found when it connected, for its DNS and its CONNECT: a
	// recovery meanwhile never mixes the old route with the new one. Without a route, both refuse.
	handlers := func(current *proxyRoute) (socks5.DialFunc, socks5.ResolveFunc) {
		dial := func(ctx context.Context, destination netip.AddrPort) (socks5.Stream, error) {
			if current == nil {
				return nil, errors.Join(socks5.ErrNotAllowed, errRouteRecovering)
			}

			// The trust record is read again for every CONNECT: untrust-runtime stops new streams.
			rt, err := trusted()
			if err != nil {
				return nil, err
			}

			// Bounded setup; the stream itself lives on ctx.
			setup, cancel := context.WithTimeout(ctx, proxySetupTimeout)
			defer cancel()

			helper, err := transport.HelperInfo(setup)
			if err != nil {
				return nil, err
			}

			capability, err := authority.MintProxyStream(current.reservationID, destination, keys, rt, helper, s.d.now())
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
			if current.guard != nil {
				if err := current.guard(); err != nil {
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
			cache = current.dns
		}

		accept := func(ip netip.Addr) bool {
			return current != nil && control.ValidLabProxyDestination(netip.AddrPortFrom(ip, 443), current.identIPv4)
		}

		resolve := socks5.NewCachingResolver(dial, accept, cache)

		// The helper answers a destination it could not reach with RUNTIME_UNAVAILABLE. A runtime that
		// failed before the helper answered, LAB_BUSY and refusals say nothing about the address.
		return socks5.ForgetUnreachable(dial, resolve, cache, accept, func(err error) bool {
			return errors.Is(err, labruntime.ErrHelperRefusedStream) &&
				labruntime.ErrorCode(err) == labruntime.CodeRuntimeUnavailable
		})
	}

	slot := make(chan struct{}, socksMaxClients)
	waiting := make(chan struct{}, socksMaxWaiting)

	var clients sync.WaitGroup

	// A listener failure cancels the clients before waiting for them.
	defer func() {
		stop()
		clients.Wait()
	}()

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

			timer := time.NewTimer(socksSlotWait)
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

			dial, resolve := handlers(route())

			if err := serveConn(ctx, conn, username, password, dial, resolve); err != nil {
				fmt.Fprintln(os.Stderr, "proxy client:", err)
			}
		}()
	}
}
