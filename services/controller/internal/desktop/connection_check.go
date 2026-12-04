package desktop

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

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

// checkProxySchemes is the proxy URL Go's transport is given for each endpoint protocol; it sends
// names to a SOCKS5 proxy unresolved.
var checkProxySchemes = map[string]string{control.ProxyProtocolSOCKS5: "socks5", control.ProxyProtocolHTTPConnect: "http"}

// validCheckURL accepts an HTTPS address answering one plain-text IPv4 address, with nothing that
// could carry a credential.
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

// checkTarget is a served endpoint whose route is published, with the address of its hold.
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

// CheckConnection asks checkURL for this machine's public address through the endpoint's own
// listener, as a client of it would, and compares the answer with the address its hold reserved.
// The transport dials the listener only: no byte of the check leaves outside the tunnel.
func (e *labEngine) CheckConnection(ctx context.Context, endpointID, checkURL string, step Step) (string, error) {
	if err := step("check_endpoint", false); err != nil {
		return "", err
	}

	target, err := e.endpoints.checkTarget(endpointID)
	if err != nil {
		return "", err
	}

	if e.deps.OpenKeys == nil {
		return "", labruntime.Errorf(CodeKeysUnavailable, "the controller key could not be opened")
	}

	keys, err := e.deps.OpenKeys(e.dataDir)
	if err != nil {
		return "", labruntime.Errorf(CodeKeysUnavailable, "the controller key could not be opened")
	}

	credentials, err := control.LoadEndpointCredentials(e.dataDir, keys, endpointID)
	if errors.Is(err, control.ErrNotFound) {
		return "", labruntime.Errorf(CodeEndpointNotFound, "endpoint not found")
	}

	if err != nil {
		return "", labruntime.Errorf(CodeKeysUnavailable, "the endpoint's credentials could not be derived")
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

	proxy := &url.URL{Scheme: scheme, User: url.UserPassword(credentials.Username, credentials.Password), Host: listener}
	dialer := &net.Dialer{Timeout: e.checkTimeout}

	transport := &http.Transport{
		Proxy: http.ProxyURL(proxy),
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			if address != listener {
				return nil, errors.New("the check dials the endpoint only")
			}

			return dialer.DialContext(ctx, "tcp4", address)
		},
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: e.checkRoots},
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, checkURL, nil)
	if err != nil {
		return netip.Addr{}, err
	}

	response, err := client.Do(request)
	if err != nil {
		return netip.Addr{}, errors.New("the check request failed: " + strings.ReplaceAll(err.Error(), credentials.Password, "***"))
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return netip.Addr{}, errors.New("the check answered " + response.Status)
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
