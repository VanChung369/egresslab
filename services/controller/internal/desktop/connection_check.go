package desktop

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const (
	CodeEndpointNotServed = "ENDPOINT_NOT_SERVED"
	CodeCheckFailed       = "CONNECTION_CHECK_FAILED"
	CodeEgressMismatch    = "EGRESS_MISMATCH"

	maxCheckURL   = 2048
	maxCheckReply = 64
)

// Go's transport sends names to a "socks5" proxy unresolved.
var checkProxySchemes = map[string]string{control.ProxyProtocolSOCKS5: "socks5", control.ProxyProtocolHTTPConnect: "http"}

// The Mozilla public root bundle from https://curl.se/docs/caextract.html, dated 2026-12-03
// and distributed under MPL 2.0. A private pool keeps hostname and chain verification in Go,
// so the macOS and Windows platform verifiers cannot fetch certificates outside the tunnel.
//
//go:embed check-roots.pem
var checkRootPEM []byte

var connectionCheckRoots = sync.OnceValues(func() (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(checkRootPEM) {
		return nil, errors.New("the connection check's built-in trust store is unreadable")
	}
	return pool, nil
})

// validCheckURL accepts HTTPS only, with nothing that could carry a credential.
func validCheckURL(raw string) bool {
	if raw == "" || len(raw) > maxCheckURL {
		return false
	}

	u, err := url.Parse(raw)

	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == "" &&
		u.Opaque == ""
}

type checkTarget struct {
	endpoint      control.ProxyEndpoint
	ipv4          string
	reservationID string
	runtimeID     string
}

func (r *endpointRegistry) checkTarget(endpointID string) (checkTarget, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.served[endpointID]
	if !ok || !s.serving || s.stopping {
		return checkTarget{}, labruntime.Errorf(CodeEndpointNotServed, "the endpoint is not served")
	}

	p := r.profiles[s.endpoint.ProfileID]
	if p == nil {
		return checkTarget{}, labruntime.Errorf(CodeEndpointNotServed, "the endpoint is not served")
	}

	live := p.lives[endpointID]
	if p.recovering || live == nil || p.routes.Route(endpointID) == nil {
		return checkTarget{}, labruntime.Errorf(CodeProfileRecovering, "the profile's route is being recovered")
	}

	return checkTarget{endpoint: s.endpoint, ipv4: live.Plan.IPv4, reservationID: live.Plan.ReservationID,
		runtimeID: live.Plan.RuntimeID}, nil
}

// The transport dials the endpoint's listener only: no byte of the check leaves outside the tunnel.
func (e *labEngine) CheckConnection(ctx context.Context, endpointID, checkURL string, step Step) (string, error) {
	if err := step("check_endpoint", false); err != nil {
		return "", err
	}

	target, err := e.endpoints.checkTarget(endpointID)
	if err != nil {
		return "", err
	}

	var credentials control.EndpointCredentials
	if !target.endpoint.NoAuthentication {
		if e.deps.OpenKeys == nil {
			return "", labruntime.Errorf(CodeKeysUnavailable, "the controller key could not be opened")
		}

		keys, err := e.deps.OpenKeys(e.dataDir)
		if err != nil {
			return "", labruntime.Errorf(CodeKeysUnavailable, "the controller key could not be opened")
		}

		credentials, err = control.LoadEndpointCredentials(e.dataDir, keys, endpointID)
		if errors.Is(err, control.ErrNotFound) {
			return "", labruntime.Errorf(CodeEndpointNotFound, "endpoint not found")
		}

		if err != nil {
			return "", labruntime.Errorf(CodeKeysUnavailable, "the endpoint's credentials could not be derived")
		}
	}

	if err := step("request", false); err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, e.checkTimeout)
	defer cancel()

	// The answer is kept only as matched or not: the address a mismatch answered is not.
	checked := IPHistoryEntry{At: e.deps.Now().UTC(), Kind: IPCheckMatched, ProfileID: target.endpoint.ProfileID,
		RuntimeID: target.runtimeID, ReservationID: target.reservationID, EndpointID: target.endpoint.ID, EgressIPv4: target.ipv4}

	answer, err := e.askThroughEndpoint(ctx, target.endpoint, credentials, checkURL)

	switch {
	case err != nil:
		checked.Kind, checked.ErrorCode = IPCheckFailed, CodeCheckFailed
		e.ips.check(checked)

		return "", labruntime.Errorf(CodeCheckFailed, err.Error())
	case answer.String() != target.ipv4:
		checked.Kind, checked.ErrorCode = IPCheckMismatch, CodeEgressMismatch
		e.ips.check(checked)

		return "", labruntime.Errorf(CodeEgressMismatch, "the check answered another address than the hold's")
	}

	e.ips.check(checked)

	return target.ipv4, nil
}

func (e *labEngine) askThroughEndpoint(ctx context.Context, endpoint control.ProxyEndpoint,
	credentials control.EndpointCredentials, checkURL string) (netip.Addr, error) {
	listener := net.JoinHostPort(endpoint.ListenHost, strconv.Itoa(endpoint.Port))

	scheme, ok := checkProxySchemes[endpoint.Protocol]
	if !ok {
		return netip.Addr{}, errors.New("unsupported proxy protocol")
	}

	roots := e.checkRoots
	if roots == nil {
		var err error
		if roots, err = connectionCheckRoots(); err != nil {
			return netip.Addr{}, err
		}
	}

	proxy := &url.URL{Scheme: scheme, Host: listener}
	if !endpoint.NoAuthentication {
		proxy.User = url.UserPassword(credentials.Username, credentials.Password)
	}
	dialer := &net.Dialer{Timeout: e.checkTimeout}

	transport := &http.Transport{
		Proxy: http.ProxyURL(proxy),
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			if address != listener {
				return nil, errors.New("the check dials the endpoint only")
			}

			return dialer.DialContext(ctx, "tcp4", address)
		},
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, checkURL, nil)
	if err != nil {
		return netip.Addr{}, errors.New("the check URL could not be used")
	}

	response, err := client.Do(request)
	if err != nil {
		return netip.Addr{}, errors.New("the check request failed")
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return netip.Addr{}, errors.New("the check answered HTTP " + strconv.Itoa(response.StatusCode))
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxCheckReply+1))
	if err != nil || len(body) > maxCheckReply {
		return netip.Addr{}, errors.New("the check answer could not be read")
	}

	address, err := netip.ParseAddr(strings.TrimSpace(string(body)))
	if err != nil || !address.Is4() {
		return netip.Addr{}, errors.New("the check did not answer one IPv4 address")
	}

	return address, nil
}
