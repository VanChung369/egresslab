package wstunnel

import (
	"errors"
	"net"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"

	"github.com/VanChung369/egresslab/services/network-agent/internal/transport"
)

var ErrClientRefused = errors.New("wstunnel client settings refused")

const (
	trustVariable  = "SSL_CERT_FILE"
	secretVariable = "WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX"
	verifyFlag     = "--tls-verify-certificate"
	relayScheme    = "wss://"
	tunnelScheme   = "udp://"
	tunnelOptions  = "?timeout_sec=0"
)

var (
	clientVariables = []string{trustVariable, secretVariable}
	relayName       = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	relaySecret     = regexp.MustCompile(`^[A-Za-z0-9_-]{32,128}$`)
)

// Client is every input of a relay client. None can weaken TLS: the scheme is always wss and the
// certificate check always on; the secret travels in the environment, never in the arguments.
type Client struct {
	Relay     string
	RelayPort uint16
	Listen    netip.AddrPort
	Target    netip.AddrPort
	TrustFile string
	Secret    string
}

func (Adapter) ClientLaunch(c Client) (transport.Launch, error) {
	if !validRelay(c.Relay) || c.RelayPort == 0 || !validTunnelEnd(c.Listen) || !validTunnelEnd(c.Target) ||
		!path.IsAbs(c.TrustFile) || path.Clean(c.TrustFile) != c.TrustFile || !relaySecret.MatchString(c.Secret) {
		return transport.Launch{}, ErrClientRefused
	}
	tunnel := tunnelScheme + c.Listen.String() + ":" + c.Target.String() + tunnelOptions
	relay := relayScheme + net.JoinHostPort(c.Relay, strconv.Itoa(int(c.RelayPort)))
	return transport.Launch{
		Args:    []string{"client", verifyFlag, "-L", tunnel, relay},
		Allowed: slices.Clone(clientVariables),
		Values:  map[string]string{trustVariable: c.TrustFile, secretVariable: c.Secret},
	}, nil
}

func validRelay(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == "" && !addr.IsUnspecified() && !addr.Is4In6()
	}
	return len(host) <= 253 && relayName.MatchString(host)
}

// IPv4 only: wstunnel's bracketed IPv6 tunnel syntax is untested here.
func validTunnelEnd(end netip.AddrPort) bool {
	return end.IsValid() && end.Addr().Is4() && !end.Addr().IsUnspecified() && end.Port() != 0
}
