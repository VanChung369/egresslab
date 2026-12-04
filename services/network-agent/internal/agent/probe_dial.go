package agent

import (
	"context"
	"errors"
	"net"
	"net/netip"
)

var ErrProbeDestination = errors.New("probe destination is not authorized")

type probeDialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// pinnedProbeDial permits only target on TCP port 443 and never passes a hostname to dial, so no
// resolver is ever consulted.
func pinnedProbeDial(target netip.Addr, dial probeDialFunc) probeDialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if !target.Is4() || dial == nil {
			return nil, ErrProbeDestination
		}

		if network != "tcp" && network != "tcp4" {
			return nil, ErrProbeDestination
		}

		expected := netip.AddrPortFrom(target, 443).String()
		if address != expected {
			return nil, ErrProbeDestination
		}

		return dial(ctx, "tcp4", expected)
	}
}

// pinnedProbeHostDial accepts only host:443; TLS still verifies the certificate for host.
func pinnedProbeHostDial(host string, target netip.Addr, dial probeDialFunc) probeDialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if host == "" || !target.Is4() || dial == nil {
			return nil, ErrProbeDestination
		}

		if address != net.JoinHostPort(host, "443") {
			return nil, ErrProbeDestination
		}

		return pinnedProbeDial(target, dial)(ctx, network, netip.AddrPortFrom(target, 443).String())
	}
}
