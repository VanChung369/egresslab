package socks5

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ResolveFunc resolves a host name to one IPv4 address for a CONNECT. The address authorizes
// nothing: the dial that follows checks it like any other destination.
type ResolveFunc func(context.Context, string) (netip.Addr, error)

const (
	maxDNSResponse = 64 * 1024
	maxDNSAliases  = 8
	dnsTimeout     = 40 * time.Second

	// dnsStreamRelease bounds the wait for the runtime to end a query's stream, so that its slot is
	// free again, as far as the controller can tell, for the CONNECT that follows.
	dnsStreamRelease = 3 * time.Second

	// Google Public DNS's JSON API, reached at a fixed address, so that nothing resolves dns.google
	// itself.
	dohName  = "dns.google"
	dohDial  = "dns.google:443"
	dohQuery = "https://dns.google/resolve?"
)

var dohAddress = netip.MustParseAddrPort("8.8.8.8:443")

var (
	errDNSResponse = errors.New("invalid DNS response")
	errDNSNoAnswer = errors.New("no acceptable IPv4 answer")
	errDNSRedirect = errors.New("DNS resolver redirected the query")
)

// Google Trust Services' roots R1, R3 and R4, from Ubuntu's ca-certificates 20260816 (SHA-256
// fingerprints D947432A…, 34D8A73E…, 349DFA40…; dns.google chains to R4 through WE2). The platform
// verifier is not used: on Windows and macOS it may fetch missing certificates over the host's own
// network, resolving their names outside the tunnel.
//
// Named one by one: a pattern would also embed any other, untracked file placed there.
//
//go:embed dohroots/gts-root-r1.pem dohroots/gts-root-r3.pem dohroots/gts-root-r4.pem
var dohRootFiles embed.FS

func dohRoots() (*x509.CertPool, error) {
	files, err := dohRootFiles.ReadDir("dohroots")
	if err != nil {
		return nil, err
	}

	pool := x509.NewCertPool()

	for _, file := range files {
		data, err := dohRootFiles.ReadFile("dohroots/" + file.Name())
		if err != nil || !pool.AppendCertsFromPEM(data) {
			return nil, errors.New("invalid built-in DNS resolver root")
		}
	}

	if len(files) == 0 {
		return nil, errors.New("no built-in DNS resolver root")
	}

	return pool, nil
}

// reservedIPv4 mirrors the controller's destination policy (control.validLabPublicIPv4), so that
// an answer it would refuse is skipped for a later one.
var reservedIPv4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

func publicIPv4(ip netip.Addr) bool {
	if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}

	for _, prefix := range reservedIPv4 {
		if prefix.Contains(ip) {
			return false
		}
	}

	return true
}

func validHostname(name string) bool {
	if len(name) == 0 || len(name) > 253 || !strings.Contains(name, ".") {
		return false
	}

	for _, suffix := range []string{".local", ".localhost", ".internal", ".home.arpa", ".onion", ".invalid", ".test"} {
		if strings.HasSuffix(name, suffix) {
			return false
		}
	}

	labels := strings.Split(name, ".")

	// No top-level domain is all digits, so such a name is an address spelled some other way.
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return false
	}

	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}

		for _, c := range label {
			if !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') && c != '-' {
				return false
			}
		}
	}

	return true
}

// NewIsolatedResolver resolves names with DNS over HTTPS through dial, the same signed stream
// transport as the CONNECTs, so a query leaves through the reservation's own tunnel and nothing
// asks the host's resolver. Each query opens one stream, to 8.8.8.8:443, and verifies dns.google's
// certificate against the built-in roots. There is no fallback. accept, when set, skips answers the
// dial's destination policy would refuse, so that a later allowed one is taken.
func NewIsolatedResolver(dial DialFunc, accept func(netip.Addr) bool) ResolveFunc {
	return NewCachingResolver(dial, accept, nil)
}

// NewCachingResolver is NewIsolatedResolver that keeps answers in cache, when set, for the clients
// of one route.
func NewCachingResolver(dial DialFunc, accept func(netip.Addr) bool, cache *DNSCache) ResolveFunc {
	roots, err := dohRoots()
	if err != nil {
		return func(context.Context, string) (netip.Addr, error) { return netip.Addr{}, err }
	}

	return newCachingResolver(dial, roots, accept, cache)
}

func newIsolatedResolver(dial DialFunc, roots *x509.CertPool, accept func(netip.Addr) bool) ResolveFunc {
	return newCachingResolver(dial, roots, accept, nil)
}

func newCachingResolver(dial DialFunc, roots *x509.CertPool, accept func(netip.Addr) bool, cache *DNSCache) ResolveFunc {
	return func(ctx context.Context, name string) (netip.Addr, error) {
		name = canonicalDNSName(name)

		if dial == nil || roots == nil || !validHostname(name) {
			return netip.Addr{}, ErrNotAllowed
		}

		query := func(ctx context.Context) ([]netip.Addr, time.Time, error) {
			return queryDoH(ctx, dial, roots, name)
		}

		var addresses []netip.Addr
		var err error

		if cache == nil {
			addresses, _, err = query(ctx)
		} else {
			addresses, err = cache.lookup(ctx, name, query)
		}

		if err != nil {
			return netip.Addr{}, err
		}

		return pickDNSAddress(addresses, accept)
	}
}

// queryDoH asks for name's addresses over one stream, and when the answer expires: its TTL counts
// from its arrival, not from the end of the wait for the stream's exit.
func queryDoH(parent context.Context, dial DialFunc, roots *x509.CertPool, name string) (
	addresses []netip.Addr, expires time.Time, resultErr error) {
	ctx, cancel := context.WithTimeout(parent, dnsTimeout)
	defer cancel()

	// Opened before the HTTP client starts, so it is never left to a dial still in progress.
	stream, err := dial(ctx, dohAddress)
	if err != nil {
		return nil, time.Time{}, err
	}

	conn, closeStream := bridgeDNSStream(ctx, stream)

	// Only an answer is followed by a CONNECT that needs the stream's slot.
	defer func() { releaseDNSStream(parent, stream, closeStream, resultErr == nil) }()

	var handed atomic.Bool

	transport := &http.Transport{
		Proxy:               nil,
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: 15 * time.Second,
		TLSClientConfig:     &tls.Config{ServerName: dohName, MinVersion: tls.VersionTLS12, RootCAs: roots},
		DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
			if address != dohDial || !handed.CompareAndSwap(false, true) {
				return nil, ErrNotAllowed
			}

			return conn, nil
		},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport:     transport,
		Timeout:       dnsTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errDNSRedirect },
	}

	query := url.Values{
		"name":               {name},
		"type":               {"A"},
		"cd":                 {"0"},
		"edns_client_subnet": {"0.0.0.0/0"},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dohQuery+query.Encode(), nil)
	if err != nil {
		return nil, time.Time{}, err
	}

	req.Header.Set("Accept", "application/dns-json")

	resp, err := client.Do(req)
	if err != nil {
		// Without the URL, which names the host.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}

		return nil, time.Time{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, time.Time{}, errors.New("DNS resolver refused the request")
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDNSResponse+1))
	if err != nil || len(raw) > maxDNSResponse {
		return nil, time.Time{}, errors.New("invalid DNS response size")
	}

	addresses, ttl, err := parseDNSAddresses(raw, name)
	if err != nil {
		return nil, time.Time{}, err
	}

	return addresses, time.Now().Add(ttl), nil
}

// releaseDNSStream closes the stream and, when wait is set, waits briefly until the runtime has
// ended it, or until ctx ends.
func releaseDNSStream(ctx context.Context, stream Stream, closeStream func(), wait bool) {
	closeStream()

	exiter, ok := stream.(interface{ Exited() <-chan struct{} })
	if !wait || !ok {
		return
	}

	timer := time.NewTimer(dnsStreamRelease)
	defer timer.Stop()

	select {
	case <-exiter.Exited():
	case <-timer.C:
	case <-ctx.Done():
	}
}

// bridgeDNSStream gives the HTTP client a net.Conn over stream: an in-memory pipe, no connection of
// its own. Everything closes together, through the returned function or at the latest when ctx
// ends.
func bridgeDNSStream(ctx context.Context, stream Stream) (net.Conn, func()) {
	client, relay := net.Pipe()

	var once sync.Once

	closeAll := func() {
		once.Do(func() {
			_ = client.Close()
			_ = relay.Close()
			_ = stream.Close()
		})
	}

	context.AfterFunc(ctx, closeAll)

	go func() {
		defer closeAll()
		_, _ = io.Copy(stream, relay)
	}()

	go func() {
		defer closeAll()
		_, _ = io.Copy(relay, stream)
	}()

	return client, closeAll
}

type dnsRecord struct {
	Name string `json:"name"`
	Type int    `json:"type"`
	TTL  int64  `json:"TTL"`
	Data string `json:"data"`
}

type dnsResponse struct {
	Status   *int        `json:"Status"`
	TC       bool        `json:"TC"`
	Question []dnsRecord `json:"Question"`
	Answer   []dnsRecord `json:"Answer"`
}

func canonicalDNSName(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, "."))
}

// pickDNSAddress takes the first public IPv4 address that accept allows (any, when nil).
func pickDNSAddress(addresses []netip.Addr, accept func(netip.Addr) bool) (netip.Addr, error) {
	for _, ip := range addresses {
		if publicIPv4(ip) && (accept == nil || accept(ip)) {
			return ip, nil
		}
	}

	return netip.Addr{}, errDNSNoAnswer
}

// parseDNSAddresses returns the public IPv4 addresses the answer gives for name, directly or through at most
// maxDNSAliases CNAMEs, and the shortest TTL of the records on that way (0 when one has none). Every
// record of each name on the way is checked first: a name with an alias has exactly one CNAME and no
// address record of either family, well formed or not.
func parseDNSAddresses(data []byte, name string) ([]netip.Addr, time.Duration, error) {
	var response dnsResponse

	if err := json.Unmarshal(data, &response); err != nil {
		return nil, 0, errDNSResponse
	}

	if response.Status == nil || *response.Status != 0 || response.TC || len(response.Question) != 1 ||
		response.Question[0].Type != 1 || canonicalDNSName(response.Question[0].Name) != name ||
		len(response.Answer) > 128 {
		return nil, 0, errDNSResponse
	}

	current := name
	seen := map[string]bool{}
	ttl := int64(math.MaxInt64)

	for aliases := 0; ; aliases++ {
		if seen[current] {
			return nil, 0, errors.New("DNS alias loop")
		}

		seen[current] = true
		alias := ""
		addressRecords := 0
		aliasTTL := int64(0)
		var addresses []netip.Addr

		for _, record := range response.Answer {
			if canonicalDNSName(record.Name) != current {
				continue
			}

			switch record.Type {
			case 1: // A
				addressRecords++

				// Only an address some route could use is kept, so that an answer without one is a
				// failure, never cached.
				if ip, err := netip.ParseAddr(record.Data); err == nil && publicIPv4(ip) {
					addresses = append(addresses, ip)
					ttl = min(ttl, record.TTL)
				}

			case 28: // AAAA
				addressRecords++

			case 5: // CNAME
				next := canonicalDNSName(record.Data)
				if alias != "" || !validHostname(next) {
					return nil, 0, errors.New("invalid DNS alias")
				}

				alias, aliasTTL = next, record.TTL
			}
		}

		if alias == "" {
			if len(addresses) == 0 {
				return nil, 0, errDNSNoAnswer
			}

			// Clamped before the conversion, which a huge TTL would overflow.
			return addresses, time.Duration(min(max(ttl, 0), int64(dnsCacheMaxTTL/time.Second))) * time.Second, nil
		}

		if addressRecords != 0 || aliases == maxDNSAliases {
			return nil, 0, errors.New("invalid DNS alias")
		}

		ttl = min(ttl, aliasTTL)
		current = alias
	}
}

// DNSCache keeps one route's answers, so that the lookups of its clients share them, and lets
// concurrent lookups of a name share one query: a page's parallel connections then cost one stream
// slot, not one each. An answer is kept for its TTL, at most dnsCacheMaxTTL, and for at most
// dnsCacheMaxEntries names. A failure is never kept, an expired answer never served, and an address
// a CONNECT could not reach is dropped from its answer (Forget).
type DNSCache struct {
	mu       sync.Mutex
	entries  map[string]dnsEntry
	inflight map[string]*dnsCall

	waiting func(name string) // tests only: a lookup is about to wait on another's query
}

const (
	dnsCacheMaxTTL     = 5 * time.Minute
	dnsCacheMaxEntries = 1024
)

type dnsEntry struct {
	addresses []netip.Addr
	expires   time.Time // with its monotonic reading: a wall-clock step changes nothing
}

type dnsCall struct {
	done      chan struct{}
	addresses []netip.Addr
	err       error
	abandoned bool // its caller's context ended: the failure is not the answer
}

func NewDNSCache() *DNSCache {
	return &DNSCache{entries: map[string]dnsEntry{}, inflight: map[string]*dnsCall{}}
}

// lookup returns name's kept addresses, or queries them once for every concurrent caller. A caller
// waiting on a query whose own caller went away asks again.
func (c *DNSCache) lookup(ctx context.Context, name string,
	query func(context.Context) ([]netip.Addr, time.Time, error)) ([]netip.Addr, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		c.mu.Lock()

		if entry, ok := c.entries[name]; ok {
			if time.Now().Before(entry.expires) {
				c.mu.Unlock()
				return entry.addresses, nil
			}

			delete(c.entries, name)
		}

		if call, ok := c.inflight[name]; ok {
			c.mu.Unlock()

			if c.waiting != nil {
				c.waiting(name)
			}

			select {
			case <-call.done:
			case <-ctx.Done():
			}

			// A caller whose context ended takes no result, even one that arrived together with the end.
			if err := ctx.Err(); err != nil {
				return nil, err
			}

			if call.abandoned {
				continue
			}

			return call.addresses, call.err
		}

		// Checked again under the lock: a caller whose context ended while it waited for the lock
		// starts no query.
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return nil, err
		}

		call := &dnsCall{done: make(chan struct{})}
		c.inflight[name] = call
		c.mu.Unlock()

		return c.lead(ctx, name, call, query)
	}
}

var errDNSQueryUnfinished = errors.New("DNS query did not finish")

// lead runs name's query for every caller. Its result is published, and the name released, on every
// way out of the query, a panic included.
func (c *DNSCache) lead(ctx context.Context, name string, call *dnsCall,
	query func(context.Context) ([]netip.Addr, time.Time, error)) (addresses []netip.Addr, err error) {
	var expires time.Time

	err = errDNSQueryUnfinished

	defer func() {
		call.addresses, call.err, call.abandoned = addresses, err, err != nil && ctx.Err() != nil

		c.mu.Lock()
		delete(c.inflight, name)

		if err == nil && time.Now().Before(expires) {
			c.keep(name, addresses, expires)
		}

		c.mu.Unlock()
		close(call.done)
	}()

	addresses, expires, err = query(ctx)

	return addresses, err
}

// keep stores an answer until expires, at most dnsCacheMaxTTL from now, making room first: expired
// entries go, then any.
func (c *DNSCache) keep(name string, addresses []netip.Addr, expires time.Time) {
	now := time.Now()

	if latest := now.Add(dnsCacheMaxTTL); expires.After(latest) {
		expires = latest
	}

	if _, exists := c.entries[name]; !exists && len(c.entries) >= dnsCacheMaxEntries {
		for key, entry := range c.entries {
			if !now.Before(entry.expires) {
				delete(c.entries, key)
			}
		}

		for key := range c.entries {
			if len(c.entries) < dnsCacheMaxEntries {
				break
			}

			delete(c.entries, key)
		}
	}

	c.entries[name] = dnsEntry{addresses: addresses, expires: expires}
}

// ForgetUnreachable wraps one client's dial and resolve, used one after the other: when the dial to
// the address the lookup gave fails and unreachable says the address is at fault, cache drops that
// address. Other failures (a busy runtime, a refusal) say nothing about the address and keep it.
func ForgetUnreachable(dial DialFunc, resolve ResolveFunc, cache *DNSCache, accept func(netip.Addr) bool,
	unreachable func(error) bool) (DialFunc, ResolveFunc) {
	var name string
	var resolved netip.Addr

	noting := func(ctx context.Context, host string) (netip.Addr, error) {
		ip, err := resolve(ctx, host)
		if err == nil {
			name, resolved = host, ip
		}

		return ip, err
	}

	forgetting := func(ctx context.Context, destination netip.AddrPort) (Stream, error) {
		stream, err := dial(ctx, destination)
		if err != nil && name != "" && destination.Addr() == resolved && unreachable(err) {
			cache.Forget(name, resolved, accept)
		}

		return stream, err
	}

	return forgetting, noting
}

// Forget drops ip from name's kept answer after a CONNECT to ip failed, so that the next lookup takes
// the answer's next address instead of the dead one for the whole TTL. With no address left that
// accept allows, the answer goes and the next lookup asks again.
func (c *DNSCache) Forget(name string, ip netip.Addr, accept func(netip.Addr) bool) {
	if c == nil {
		return
	}

	name = canonicalDNSName(name)

	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.entries[name]
	if !ok || !slices.Contains(entry.addresses, ip) {
		return
	}

	// A new slice: lookups already handed out the old one.
	rest := make([]netip.Addr, 0, len(entry.addresses)-1)
	for _, address := range entry.addresses {
		if address != ip {
			rest = append(rest, address)
		}
	}

	if _, err := pickDNSAddress(rest, accept); err != nil {
		delete(c.entries, name)
		return
	}

	c.entries[name] = dnsEntry{addresses: rest, expires: entry.expires}
}
