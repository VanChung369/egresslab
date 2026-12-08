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
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
	"github.com/VanChung369/egresslab/services/controller/internal/socks5"
)

type proxyRoute = labops.ProxyRoute

func validSocksPort(raw string) bool { return labops.ValidProxyPort(raw) }

func randomToken(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	return hex.EncodeToString(raw), nil
}

// serveSocks serves on 127.0.0.1 only, up to socksMaxClients clients at once. labops.ListenProxy
// authorizes every CONNECT on its own; nothing changes global readiness or opens on the LAN.
func (s *session) serveSocks(reservationID, portArg string) error {
	return s.serveSocksForTopology(reservationID, portArg, false)
}

func (s *session) serveRouteSocks(reservationID, portArg string) error {
	return s.serveSocksForTopology(reservationID, portArg, true)
}

func (s *session) serveSocksForTopology(reservationID, portArg string, doubleHop bool) error {
	authority, keys, err := s.openReservationAuthority()
	if err != nil {
		return err
	}

	hold, err := authority.Lookup(reservationID)
	if err != nil {
		return reservationCommandError(err)
	}

	// As serve-endpoint reads its endpoint: a profile deleted from the controller, or one whose route
	// the helper cannot build, gets no new stream.
	guard := func() error {
		if doubleHop {
			return labops.ValidateRouteTrafficProfile(s.dataDir, hold.Owner)
		}
		profile, err := loadProfile(s.dataDir, hold.Owner.ProfileID)
		if err != nil {
			return err
		}

		return labops.RequireSingleHop(profile)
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

	route := &proxyRoute{ReservationID: reservationID, IdentIPv4: hold.IdentIPv4, Guard: guard, DNS: socks5.NewDNSCache()}
	if doubleHop {
		setup, cancel := context.WithTimeout(parent, labops.ProxySetupTimeout)
		ops := s.ops()
		ops.Ctx = setup
		status, err := ops.RequireRouteTraffic(hold.ID)
		cancel()
		if err != nil {
			return err
		}
		if status.Reservation.ID != hold.ID || status.Reservation.Owner != hold.Owner ||
			status.Reservation.IPv4 != hold.IPv4 || status.AuthorityID != authority.Info().ID {
			return labruntime.Errorf(labruntime.CodeOwnershipMismatch, "route reservation changed")
		}
		route.MinimumHelperInterface = control.LabRouteTrafficInterface
	} else {
		if err := s.requirePreparingHelper(parent, hold.Owner, hold.PublicKeySHA256); err != nil {
			return err
		}
		if err := s.requirePreparedLease(hold.Owner.ProfileID, hold.Owner.Namespace, hold.ID, authority.Info().ID,
			false); err != nil {
			return err
		}
	}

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

	if err := s.announceProxy(listener, protocol); err != nil {
		return err
	}
	return s.serveProxyListener(ctx, listener)
}

func (s *session) announceProxy(listener *labops.ProxyListener, protocol string) error {
	served := listener.Credentials()

	return s.print(struct {
		Listen           string `json:"listen"`
		Protocol         string `json:"protocol"`
		Username         string `json:"username,omitempty"`
		Password         string `json:"password,omitempty"`
		NoAuthentication bool   `json:"no_authentication,omitempty"`
		ReservationID    string `json:"reservation_id"`
		NetworkReady     bool   `json:"network_ready"`
	}{listener.Addr(), protocol, served.Username, served.Password, served.NoAuthentication, listener.ReservationID(), false})
}

func (s *session) serveProxyListener(ctx context.Context, listener *labops.ProxyListener) error {
	return listener.Serve(ctx, func(err error) { fmt.Fprintln(os.Stderr, "proxy client:", err) })
}
