package desktop

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/socks5"
)

const checkedIPv4 = "192.0.2.10"

type connectProxy struct {
	listener net.Listener
	upstream string

	mu       sync.Mutex
	targets  []string
	username string
	password string
}

func (p *connectProxy) serve() {
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}

		go p.handle(conn)
	}
}

func (p *connectProxy) handle(conn net.Conn) {
	defer conn.Close()

	request, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil || request.Method != http.MethodConnect {
		return
	}

	p.mu.Lock()
	p.targets = append(p.targets, request.Host)

	if header := request.Header.Get("Proxy-Authorization"); len(header) > len("Basic ") {
		decoded, _ := base64.StdEncoding.DecodeString(header[len("Basic "):])
		p.username, p.password, _ = strings.Cut(string(decoded), ":")
	}
	p.mu.Unlock()

	upstream, err := net.Dial("tcp4", p.upstream)
	if err != nil {
		return
	}
	defer upstream.Close()

	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}

	go func() { _, _ = io.Copy(upstream, conn) }()
	_, _ = io.Copy(conn, upstream)
}

// socksProxy checks the endpoint's credentials and resolves names itself.
type socksProxy struct {
	listener net.Listener
	upstream string
	creds    func() control.EndpointCredentials

	mu    sync.Mutex
	names []string
	dials []netip.AddrPort
}

type tcpStream struct{ *net.TCPConn }

func (tcpStream) BoundAddr() netip.AddrPort { return netip.MustParseAddrPort("10.0.0.2:40000") }

func (p *socksProxy) serve() {
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}

		go func() {
			credentials := p.creds()

			dial := func(_ context.Context, destination netip.AddrPort) (socks5.Stream, error) {
				p.mu.Lock()
				p.dials = append(p.dials, destination)
				p.mu.Unlock()

				upstream, err := net.Dial("tcp4", p.upstream)
				if err != nil {
					return nil, err
				}

				return tcpStream{upstream.(*net.TCPConn)}, nil
			}

			resolve := func(_ context.Context, name string) (netip.Addr, error) {
				p.mu.Lock()
				p.names = append(p.names, name)
				p.mu.Unlock()

				return netip.MustParseAddr("192.0.2.80"), nil
			}

			_ = socks5.ServeConnWithResolver(context.Background(), conn.(*net.TCPConn), credentials.Username,
				credentials.Password, dial, resolve)
		}()
	}
}

type checkFixture struct {
	*engineFixture
	endpointID string
	proxy      *connectProxy
	socks      *socksProxy
	answer     atomic.Value
	profile    *profileServe
}

func newCheckFixture(t *testing.T) *checkFixture {
	return newProtocolCheckFixture(t, control.ProxyProtocolHTTPConnect)
}

func newProtocolCheckFixture(t *testing.T, protocol string) *checkFixture {
	t.Helper()

	f := &checkFixture{engineFixture: newEngineFixture(t, testNamespace)}
	f.answer.Store(checkedIPv4 + "\n")

	echo := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := f.answer.Load().(string)
		if answer == "" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}

		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(echo.Close)

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	port := listener.Addr().(*net.TCPAddr).Port

	endpoint, err := f.store.CreateEndpoint("Checked", protocol, f.profileID, port)
	if err != nil {
		t.Fatal(err)
	}

	if protocol == control.ProxyProtocolSOCKS5 {
		f.socks = &socksProxy{listener: listener, upstream: echo.Listener.Addr().String(), creds: func() control.EndpointCredentials {
			credentials, err := control.LoadEndpointCredentials(f.dataDir, fakeKeys{seed: 7}, endpoint.ID)
			if err != nil {
				t.Error(err)
			}
			return credentials
		}}
		go f.socks.serve()
	} else {
		f.proxy = &connectProxy{listener: listener, upstream: echo.Listener.Addr().String()}
		go f.proxy.serve()
	}

	f.endpointID = endpoint.ID
	f.engine.deps.OpenKeys = func(string) (keystore.KeyStore, error) { return fakeKeys{seed: 7}, nil }
	f.engine.checkRoots = echo.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	f.engine.checkTimeout = 5 * time.Second

	if err := f.engine.endpoints.claim(endpoint); err != nil {
		t.Fatal(err)
	}

	live := testLive(endpoint.ID, testHold)
	live.Plan.ProfileID, live.Plan.IPv4 = f.profileID, checkedIPv4

	if f.profile, _, err = f.engine.endpoints.join(live, nil); err != nil {
		t.Fatal(err)
	}

	f.engine.endpoints.serve(endpoint.ID, &fakeListener{reservationID: testHold, ended: make(chan error, 1)}, time.Now())
	t.Cleanup(func() { _ = f.engine.endpoints.stopAll([]string{endpoint.ID}, time.Second) })

	return f
}

func (f *checkFixture) check() (string, error) {
	return f.engine.CheckConnection(context.Background(), f.endpointID, "https://example.com/ip", f.step)
}

func TestConnectionCheckGoesThroughTheEndpoint(t *testing.T) {
	f := newCheckFixture(t)

	if _, err := f.engine.Admit(OperationRequest{Kind: OpCheckConnection, EndpointID: f.endpointID}); err != nil {
		t.Fatal(err)
	}

	ip, err := f.check()
	if err != nil || ip != checkedIPv4 {
		t.Fatalf("%q %v", ip, err)
	}

	credentials, err := control.LoadEndpointCredentials(f.dataDir, fakeKeys{seed: 7}, f.endpointID)
	if err != nil {
		t.Fatal(err)
	}

	f.proxy.mu.Lock()
	targets, username, password := f.proxy.targets, f.proxy.username, f.proxy.password
	f.proxy.mu.Unlock()

	if len(targets) != 1 || targets[0] != "example.com:443" || username != credentials.Username || password != credentials.Password {
		t.Fatalf("the proxy saw %v, user %q, its password matched: %v", targets, username, password == credentials.Password)
	}
}

// The name goes to the endpoint unresolved, and the endpoint's credentials pass its check.
func TestConnectionCheckOverSOCKS5(t *testing.T) {
	f := newProtocolCheckFixture(t, control.ProxyProtocolSOCKS5)

	ip, err := f.check()
	if err != nil || ip != checkedIPv4 {
		t.Fatalf("%q %v", ip, err)
	}

	f.socks.mu.Lock()
	names, dials := f.socks.names, f.socks.dials
	f.socks.mu.Unlock()

	if !slices.Equal(names, []string{"example.com"}) || !slices.Equal(dials, []netip.AddrPort{netip.MustParseAddrPort("192.0.2.80:443")}) {
		t.Fatalf("names %v, dials %v", names, dials)
	}

	f.answer.Store("192.0.2.11")

	if _, err := f.check(); code(err) != CodeEgressMismatch {
		t.Fatalf("another address: %v", err)
	}
}

func TestConnectionCheckRefusals(t *testing.T) {
	f := newCheckFixture(t)

	f.answer.Store("192.0.2.11")

	if _, err := f.check(); code(err) != CodeEgressMismatch {
		t.Fatalf("another address: %v", err)
	}

	for _, answer := range []string{"", "2001:db8::1", "not an address", checkedIPv4 + "\n" + checkedIPv4} {
		f.answer.Store(answer)

		if _, err := f.check(); code(err) != CodeCheckFailed {
			t.Fatalf("%q: %v", answer, err)
		}
	}

	f.answer.Store(checkedIPv4)
	f.engine.endpoints.suspend(f.profile)

	if _, err := f.check(); code(err) != CodeProfileRecovering {
		t.Fatalf("while recovering: %v", err)
	}

	f.engine.endpoints.publish(f.profile, nil)

	if _, err := f.check(); err != nil {
		t.Fatalf("after the recovery: %v", err)
	}

	if err := f.engine.endpoints.stopAll([]string{f.endpointID}, time.Second); err != nil {
		t.Fatal(err)
	}

	if _, err := f.check(); code(err) != CodeEndpointNotServed {
		t.Fatalf("stopped: %v", err)
	}

	if _, err := f.engine.Admit(OperationRequest{Kind: OpCheckConnection, EndpointID: f.endpointID}); code(err) != CodeEndpointNotServed {
		t.Fatalf("admitted a stopped endpoint: %v", err)
	}
}

// dialedStream is a proxy stream the fake runtime carries to a local server.
type dialedStream struct {
	*net.TCPConn
	fin  atomic.Bool
	done chan struct{}
	once sync.Once
}

func (s *dialedStream) Read(p []byte) (int, error) {
	n, err := s.TCPConn.Read(p)
	if err == io.EOF {
		s.fin.Store(true)
	}

	return n, err
}

func (s *dialedStream) Close() error {
	s.once.Do(func() { close(s.done) })

	return s.TCPConn.Close()
}

func (s *dialedStream) BoundAddr() netip.AddrPort { return netip.MustParseAddrPort("10.0.0.2:40000") }
func (s *dialedStream) Done() <-chan struct{}     { return s.done }
func (s *dialedStream) ReadEndedByFin() bool      { return s.fin.Load() }
func (s *dialedStream) Exited() <-chan struct{}   { return s.done }

// The check through a listener listenEndpoint serves: its CONNECT is a stream signed for the hold,
// carried to a local HTTPS server at the destination's address; a name is first resolved by
// dns.google over another.
func TestConnectionCheckThroughTheServedListener(t *testing.T) {
	n := newInternet(t)
	destination := netip.MustParseAddrPort("93.184.216.34:443")

	var answer atomic.Value
	answer.Store("8.8.4.4\n")

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, answer.Load().(string))
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{n.ca.issue(t, "example.com", destination.Addr())}}
	server.StartTLS()
	t.Cleanup(server.Close)

	// After the servers bind: its port stays free only until the listener binds it.
	f := newListenFixture(t)

	n.site(destination, server.Listener.Addr().String())
	n.answer("example.com", destination.Addr().String())
	n.serve(t, f)

	f.engine.checkRoots = n.ca.pool
	f.engine.checkTimeout = 10 * time.Second

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	check := func(url string) (string, error) {
		return f.engine.CheckConnection(context.Background(), f.endpointID, url, f.step)
	}

	byAddress := "https://" + destination.Addr().String() + "/ip"

	if ip, err := check(byAddress); err != nil || ip != "8.8.4.4" {
		t.Fatalf("%q %v", ip, err)
	}

	answer.Store("8.8.8.8")

	if _, err := check(byAddress); code(err) != CodeEgressMismatch {
		t.Fatalf("another address: %v", err)
	}

	held := signedStream(destination, f.holdID)

	if _, streams := f.rt.recorded(0); !slices.Equal(signedStreams(streams), []string{held, held}) {
		t.Fatalf("CONNECT streams %v", signedStreams(streams))
	}

	answer.Store("8.8.4.4")

	if ip, err := check("https://example.com/ip"); err != nil || ip != "8.8.4.4" {
		t.Fatalf("a name: %q %v", ip, err)
	}

	answer.Store("8.8.8.8")

	if _, err := check("https://example.com/ip"); code(err) != CodeEgressMismatch {
		t.Fatalf("a name, another address: %v", err)
	}

	// The second lookup is the route's cached answer.
	want := []string{held, held, signedStream(dohDestination, f.holdID), held, held}
	if _, streams := f.rt.recorded(0); !slices.Equal(signedStreams(streams), want) {
		t.Fatalf("streams %v, want %v", signedStreams(streams), want)
	}
}
