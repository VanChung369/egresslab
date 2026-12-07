package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	managedCloudflareSourceID = "cloudflare_trace"
	managedIdentSourceID      = "ident_me"

	managedProbeMaxHeaderBytes = 16 * 1024

	// The source failures seen so far all came before TCP connected, so a short connect timeout leaves
	// more rechecks within the monitor's health. TLS and the response keep egressProbeTimeout.
	managedProbeConnectTimeout = 4 * time.Second
)

type managedProbeHTTPSource struct {
	managedProbeSourceSpec

	host string
	path string
}

// identPin comes from trusted provisioning only: never from an IPC request, an environment variable or
// an automatic DNS lookup.
func managedProbeHTTPSources(identPin netip.Addr) ([]managedProbeHTTPSource, error) {
	cloudflare, err := managedProbeHTTPSourceFor(managedCloudflareSourceID, netip.MustParseAddr("1.1.1.1"))
	if err != nil {
		return nil, err
	}

	ident, err := managedProbeHTTPSourceFor(managedIdentSourceID, identPin)
	if err != nil {
		return nil, err
	}

	specs := []managedProbeSourceSpec{cloudflare.managedProbeSourceSpec, ident.managedProbeSourceSpec}
	if err := validateManagedProbeSources(specs); err != nil {
		return nil, err
	}

	return []managedProbeHTTPSource{cloudflare, ident}, nil
}

// The caller stays responsible for where destination came from and for authorizing it.
func managedProbeHTTPSourceFor(id string, destination netip.Addr) (managedProbeHTTPSource, error) {
	var source managedProbeHTTPSource

	switch id {
	case managedCloudflareSourceID:
		source = managedProbeHTTPSource{
			managedProbeSourceSpec: managedProbeSourceSpec{
				id:          managedCloudflareSourceID,
				operator:    "cloudflare",
				destination: destination,
			},
			host: "1.1.1.1",
			path: "/cdn-cgi/trace",
		}

	case managedIdentSourceID:
		source = managedProbeHTTPSource{
			managedProbeSourceSpec: managedProbeSourceSpec{
				id:          managedIdentSourceID,
				operator:    "ident_me",
				destination: destination,
			},
			host: "4.ident.me",
			path: "/",
		}

	default:
		return managedProbeHTTPSource{}, ErrManagedProbeSourcePolicy
	}

	if err := source.validate(); err != nil {
		return managedProbeHTTPSource{}, err
	}

	return source, nil
}

// FetchManagedProbeSource is the worker's entry point. It opens no firewall window and its result is
// not managed tunnel evidence: the privileged parent chooses the destination and parses the body itself.
func FetchManagedProbeSource(ctx context.Context, sourceID string, destination netip.Addr) ([]byte, error) {
	source, err := managedProbeHTTPSourceFor(sourceID, destination)
	if err != nil {
		return nil, err
	}

	return fetchManagedProbeBody(ctx, source)
}

func (s managedProbeHTTPSource) validate() error {
	if _, err := parseCandidateIPv4(s.destination.String()); err != nil {
		return ErrManagedProbeSourcePolicy
	}

	switch s.id {
	case managedCloudflareSourceID:
		if s.operator != "cloudflare" || s.host != "1.1.1.1" || s.path != "/cdn-cgi/trace" ||
			s.destination.String() != "1.1.1.1" {
			return ErrManagedProbeSourcePolicy
		}

	case managedIdentSourceID:
		if s.operator != "ident_me" || s.host != "4.ident.me" || s.path != "/" || s.destination.String() == "1.1.1.1" {
			return ErrManagedProbeSourcePolicy
		}

	default:
		return ErrManagedProbeSourcePolicy
	}

	return nil
}

func (s managedProbeHTTPSource) url() string {
	return "https://" + s.host + s.path
}

// newManagedProbeHTTPClient keeps the HTTPS identity (SNI, certificate name, Host header) while TCP
// goes to the pinned address. It takes no proxy, follows no redirect and reuses no connection.
func newManagedProbeHTTPClient(host string, destination netip.Addr, dial probeDialFunc) *http.Client {
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            recordingProbeDial(pinnedProbeHostDial(host, destination, dial)),
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host},
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: managedProbeMaxHeaderBytes,
		TLSHandshakeTimeout:    egressProbeTimeout,
		ResponseHeaderTimeout:  egressProbeTimeout,
	}

	return &http.Client{
		Transport: transport,
		Timeout:   egressProbeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func newManagedProbeDialer() *net.Dialer {
	return &net.Dialer{Timeout: managedProbeConnectTimeout}
}

func dialManagedProbe(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := newManagedProbeDialer().DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	// Each probe uses one connection. A lost path must not leave the kernel retransmitting its
	// TLS close alert or FIN after the worker exits, pinning the lab namespace.
	if err := conn.(*net.TCPConn).SetLinger(0); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func fetchManagedProbeBody(ctx context.Context, source managedProbeHTTPSource) ([]byte, error) {
	if err := source.validate(); err != nil {
		return nil, err
	}

	client := newManagedProbeHTTPClient(source.host, source.destination, dialManagedProbe)
	defer client.CloseIdleConnections()

	return readManagedProbeHTTPS(ctx, client, source.url())
}

// managedProbeReason: noAnswer says nothing about the egress (it renews nothing and faults nothing);
// confirmable is outweighed on a pinned generation by the other sources answering the pin.
type managedProbeReason struct {
	line        string
	noAnswer    bool
	confirmable bool
}

// Only a source that sent nothing, or the verified host answering a service error or cutting its reply
// short, has no answer. A handshake that began like TLS and was then cut short is confirmable.
var managedProbeReasons = map[string]managedProbeReason{
	"HTTPS_NO_ANSWER":          {line: "HTTPS probe got no answer", noAnswer: true},
	"HTTPS_SOURCE_UNAVAILABLE": {line: "HTTPS probe source unavailable", noAnswer: true},
	"HTTPS_REPLY_INCOMPLETE":   {line: "HTTPS probe reply incomplete", noAnswer: true},
	"HTTPS_TLS_INTERRUPTED":    {line: "HTTPS probe TLS interrupted", confirmable: true},
	"HTTPS_TLS_ALERT":          {line: "HTTPS probe TLS alert"},
	"HTTPS_TLS_FAILED":         {line: "HTTPS probe TLS failed"},
	"HTTPS_UNEXPECTED_STATUS":  {line: "HTTPS probe unexpected status"},
	"HTTPS_INVALID_RESPONSE":   {line: "HTTPS probe invalid response"},
	"HTTPS_REQUEST_FAILED":     {line: "HTTPS probe failed"},
}

type managedProbeSourceFailure struct {
	reason string
	err    error
}

func (f *managedProbeSourceFailure) Error() string { return f.err.Error() + ": " + f.reason }

func (f *managedProbeSourceFailure) Unwrap() []error {
	if managedProbeReasons[f.reason].noAnswer {
		return []error{ErrManagedProbeNoAnswer, f.err}
	}

	return []error{f.err}
}

func probeSourceFailure(reason string, err error) error {
	return &managedProbeSourceFailure{reason: reason, err: err}
}

// managedProbeReasonOf names a source failure's reason; an untyped one has no answer or failed.
func managedProbeReasonOf(err error) string {
	var failure *managedProbeSourceFailure
	if errors.As(err, &failure) {
		if _, ok := managedProbeReasons[failure.reason]; ok {
			return failure.reason
		}
	}

	if errors.Is(err, ErrManagedProbeNoAnswer) {
		return "HTTPS_NO_ANSWER"
	}

	return "HTTPS_REQUEST_FAILED"
}

// ManagedProbeFailureLine is the worker's fixed line for a source failure; no source text reaches it.
func ManagedProbeFailureLine(err error) string {
	return managedProbeReasons[managedProbeReasonOf(err)].line
}

func readManagedProbeHTTPS(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	// Once the source sent a byte, at any layer, its reply counts; only one from the verified host may
	// fail without saying anything about the egress.
	var trace probeConnTrace
	var verified, rejected atomic.Bool

	ctx = context.WithValue(ctx, probeReceivedKey{}, &trace)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		// The request's deadline may be what Do returns even when the handshake itself was refused.
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			switch {
			case err == nil:
				verified.Store(true)
			case !probeCutOff(err):
				rejected.Store(true)
			}
		},
	})

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}

	request.Header.Set("User-Agent", "egresslab-probe/1")
	request.Header.Set("Accept-Encoding", "identity")
	request.Header.Set("Cache-Control", "no-cache, no-store")

	// A verified reply is cut short when it ends in silence, a reset, or the source closing while more
	// was still due; a complete line that does not parse is no interruption.
	cut := func(err error) bool { return probeNoAnswer(err) || trace.closed.Load() }

	response, err := client.Do(request)
	if err != nil {
		switch {
		case !trace.received.Load() && probeNoAnswer(err):
			return nil, probeSourceFailure("HTTPS_NO_ANSWER", err)
		case tlsAlertReceived(err):
			return nil, probeSourceFailure("HTTPS_TLS_ALERT", err)
		case verified.Load() && cut(err):
			return nil, probeSourceFailure("HTTPS_REPLY_INCOMPLETE", err)
		case verified.Load():
			return nil, probeSourceFailure("HTTPS_INVALID_RESPONSE", err)
		// A handshake record began, then silence or a reset. A close is not one: Go reports a TLS
		// close_notify as EOF too.
		case !rejected.Load() && trace.tlsPrefix() && probeCutOff(err):
			return nil, probeSourceFailure("HTTPS_TLS_INTERRUPTED", err)
		case trace.received.Load():
			return nil, probeSourceFailure("HTTPS_TLS_FAILED", err)
		}

		return nil, probeSourceFailure("HTTPS_REQUEST_FAILED", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		err := fmt.Errorf("probe returned HTTP %d", response.StatusCode)

		// A busy or failing service is no claim about the address.
		if verified.Load() && (response.StatusCode == http.StatusTooManyRequests ||
			response.StatusCode >= 500 && response.StatusCode <= 599) {
			return nil, probeSourceFailure("HTTPS_SOURCE_UNAVAILABLE", err)
		}

		return nil, probeSourceFailure("HTTPS_UNEXPECTED_STATUS", err)
	}

	if !identityEncodingOnly(response.Header.Values("Content-Encoding")) {
		return nil, probeSourceFailure("HTTPS_INVALID_RESPONSE", errors.New("unexpected probe response encoding"))
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxEgressProbeBytes+1))
	if err != nil {
		switch {
		case tlsAlertReceived(err):
			return nil, probeSourceFailure("HTTPS_TLS_ALERT", err)
		case verified.Load() && cut(err):
			return nil, probeSourceFailure("HTTPS_REPLY_INCOMPLETE", err)
		}

		return nil, probeSourceFailure("HTTPS_INVALID_RESPONSE", err)
	}

	if len(body) == 0 || len(body) > maxEgressProbeBytes {
		return nil, probeSourceFailure("HTTPS_INVALID_RESPONSE", ErrInvalidObservation)
	}

	return body, nil
}

// identityEncodingOnly checks every field and coding, not only the first; no field at all is identity.
func identityEncodingOnly(values []string) bool {
	for _, value := range values {
		for _, coding := range strings.Split(value, ",") {
			if !strings.EqualFold(strings.TrimSpace(coding), "identity") {
				return false
			}
		}
	}

	return true
}

func parseManagedProbeBody(source managedProbeHTTPSource, body []byte) (netip.Addr, error) {
	if err := source.validate(); err != nil {
		return netip.Addr{}, err
	}

	if len(body) == 0 || len(body) > maxEgressProbeBytes {
		return netip.Addr{}, ErrInvalidObservation
	}

	switch source.id {
	case managedCloudflareSourceID:
		ip, err := parseTraceIP(body)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("%w: invalid trace response", ErrInvalidObservation)
		}

		return parseCandidateIPv4(ip.String())

	case managedIdentSourceID:
		// One conventional line ending at most; any other whitespace or line is invalid.
		value := string(body)
		if trimmed, ok := strings.CutSuffix(value, "\r\n"); ok {
			value = trimmed
		} else {
			value = strings.TrimSuffix(value, "\n")
		}

		return parseCandidateIPv4(value)

	default:
		return netip.Addr{}, ErrManagedProbeSourcePolicy
	}
}

// probeNoAnswer: nothing came back in time, or the connection was refused, reset or closed. The
// caller asks only when the source sent no byte at all.
func probeNoAnswer(err error) bool {
	return probeCutOff(err) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// probeCutOff: nothing more came in time, or the connection was refused, reset or became
// unreachable. Unlike probeNoAnswer, a close is not one.
func probeCutOff(err error) bool {
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return true
	}

	return probeErrnoIn(err, probeLostErrnos)
}

func probeErrnoIn(err error, errnos []error) bool {
	for _, errno := range errnos {
		if errors.Is(err, errno) {
			return true
		}
	}

	return false
}

// tlsAlertReceived reports an alert the source sent, which TLS 1.3 may deliver after the handshake.
func tlsAlertReceived(err error) bool {
	var opErr *net.OpError

	return errors.As(err, &opErr) && opErr.Op == "remote error"
}

type probeReceivedKey struct{}

// probeConnTrace records what the source sent below TLS, and whether it closed or reset the connection.
type probeConnTrace struct {
	received atomic.Bool
	closed   atomic.Bool

	mu     sync.Mutex
	prefix []byte
}

func (t *probeConnTrace) record(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if room := 2 - len(t.prefix); room > 0 {
		t.prefix = append(t.prefix, p[:min(room, len(p))]...)
	}
}

// tlsPrefix: the first two bytes received begin a TLS handshake record (content type 22, major
// version 3).
func (t *probeConnTrace) tlsPrefix() bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return len(t.prefix) == 2 && t.prefix[0] == 22 && t.prefix[1] == 3
}

func recordingProbeDial(dial probeDialFunc) probeDialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}

		if trace, ok := ctx.Value(probeReceivedKey{}).(*probeConnTrace); ok {
			return receivingConn{Conn: conn, trace: trace}, nil
		}

		return conn, nil
	}
}

type receivingConn struct {
	net.Conn
	trace *probeConnTrace
}

func (c receivingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.trace.record(p[:n])
		c.trace.received.Store(true)
	}

	if errors.Is(err, io.EOF) || probeErrnoIn(err, probeResetErrnos) {
		c.trace.closed.Store(true)
	}

	return n, err
}
