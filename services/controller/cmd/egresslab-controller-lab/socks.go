package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/socks5"
)

const proxySetupTimeout = labops.ProxySetupTimeout

type proxyRoute = labops.ProxyRoute

var errRouteRecovering = labops.ErrRouteRecovering

func validSocksPort(raw string) bool { return labops.ValidProxyPort(raw) }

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

	route := &proxyRoute{ReservationID: reservationID, IdentIPv4: hold.IdentIPv4, Guard: guard, DNS: socks5.NewDNSCache()}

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

	return s.serveProxy(portArg, control.ProxyProtocolSOCKS5, credentials, authority, keys, func() *proxyRoute { return route })
}

func (s *session) trustedRuntime() (control.TrustedRuntime, error) { return s.ops().TrustedRuntime() }

func (s *session) serveProxy(portArg, protocol string, credentials func() (control.EndpointCredentials, error),
	authority *control.ReservationAuthority, keys control.LabSigner, route func() *proxyRoute) error {
	port, _ := strconv.ParseUint(portArg, 10, 16)

	listener, err := s.ops().ListenProxy(int(port), protocol, credentials, authority, keys, route)
	if err != nil {
		return err
	}
	defer listener.Close()

	parent := s.ctx
	if parent == nil {
		parent = context.Background()
	}

	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	served := listener.Credentials()

	if err := s.print(struct {
		Listen        string `json:"listen"`
		Protocol      string `json:"protocol"`
		Username      string `json:"username"`
		Password      string `json:"password"`
		ReservationID string `json:"reservation_id"`
		NetworkReady  bool   `json:"network_ready"`
	}{listener.Addr(), protocol, served.Username, served.Password, listener.ReservationID(), false}); err != nil {
		return err
	}

	return listener.Serve(ctx, func(err error) { fmt.Fprintln(os.Stderr, "proxy client:", err) })
}
