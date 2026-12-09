package desktop

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

var dohDestination = netip.MustParseAddrPort("8.8.8.8:443")

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "EgressLab test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageCertSign,
		BasicConstraintsValid: true, IsCA: true}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(cert)

	return &testCA{cert: cert, key: key, pool: pool}
}

func (ca *testCA) issue(t *testing.T, name string, ips ...netip.Addr) tls.Certificate {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, ip := range ips {
		template.IPAddresses = append(template.IPAddresses, ip.AsSlice())
	}

	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// internet is what listenRuntime's proxy streams reach: dns.google's JSON API at 8.8.8.8:443 behind a
// test CA, HTTPS sites at the addresses given, and an echo anywhere else. It counts the bytes each
// destination's streams carried.
type internet struct {
	ca         *testCA
	doh        string
	foreign    atomic.Bool // dns.google presents a certificate for its name from another CA
	dohDown    atomic.Bool // a stream to 8.8.8.8:443 fails to open
	handshakes atomic.Int64

	mu        sync.Mutex
	answers   map[string]string
	status    int           // when set, every query is answered with it
	hold      chan struct{} // when set, a query waits for its close
	held      chan string
	closeHold chan struct{} // when set, a DNS stream's Close waits for its close
	closing   chan struct{}
	queries   []string
	sites     map[netip.AddrPort]string
	carried   map[netip.AddrPort][2]int64 // written to the destination, read from it
}

func newInternet(t *testing.T) *internet {
	t.Helper()

	n := &internet{ca: newTestCA(t), answers: map[string]string{}, sites: map[netip.AddrPort]string{},
		carried: map[netip.AddrPort][2]int64{}}

	trusted := n.ca.issue(t, "dns.google")
	foreign := newTestCA(t).issue(t, "dns.google")

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	config := &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		n.handshakes.Add(1)

		if n.foreign.Load() {
			return &foreign, nil
		}
		return &trusted, nil
	}}

	server := &http.Server{Handler: http.HandlerFunc(n.resolve), ReadHeaderTimeout: 5 * time.Second,
		ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = server.Serve(tls.NewListener(l, config)) }()

	t.Cleanup(func() {
		n.release()
		_ = server.Close()
	})

	n.doh = l.Addr().String()

	return n
}

// serve has f's runtime carry its streams here and f's resolver trust this dns.google; before the
// listener starts, which copies the engine's deps. Held queries and closes end before f's cleanup.
func (n *internet) serve(t *testing.T, f *listenFixture) {
	f.engine.deps.DoHRoots = n.ca.pool
	f.rt.update(func(r *listenRuntime) { r.open = n.open })
	t.Cleanup(n.release)
}

func (n *internet) answer(name, ip string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.answers[name] = ip
}

func (n *internet) site(destination netip.AddrPort, addr string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.sites[destination] = addr
}

func (n *internet) refuseQueries(status int) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.status = status
}

// holdQueries makes each query wait for release or its connection's end; the channel names each
// query that waits.
func (n *internet) holdQueries() <-chan string {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.hold, n.held = make(chan struct{}), make(chan string, 8)

	return n.held
}

// holdDNSCloses makes each DNS stream's Close wait for release; the channel says when one waits. The
// client closes first, so its answer has arrived by then.
func (n *internet) holdDNSCloses() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.closeHold, n.closing = make(chan struct{}), make(chan struct{}, 8)

	return n.closing
}

func (n *internet) release() {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.hold != nil {
		close(n.hold)
		n.hold = nil
	}

	if n.closeHold != nil {
		close(n.closeHold)
		n.closeHold = nil
	}
}

func (n *internet) asked() []string {
	n.mu.Lock()
	defer n.mu.Unlock()

	return slices.Clone(n.queries)
}

func (n *internet) bytes(destination netip.AddrPort) [2]int64 {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.carried[destination]
}

func (n *internet) total() [2]int64 {
	n.mu.Lock()
	defer n.mu.Unlock()

	var total [2]int64
	for _, c := range n.carried {
		total[0], total[1] = total[0]+c[0], total[1]+c[1]
	}

	return total
}

func (n *internet) resolve(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")

	n.mu.Lock()
	n.queries = append(n.queries, name)
	status, hold, held, lingering := n.status, n.hold, n.held, n.closeHold != nil
	n.mu.Unlock()

	if hold != nil {
		select {
		case held <- name:
		case <-r.Context().Done():
			return
		}

		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}

	if status != 0 {
		w.WriteHeader(status)
		return
	}

	n.mu.Lock()
	ip, known := n.answers[name]
	n.mu.Unlock()

	if r.Host != "dns.google" || r.URL.Path != "/resolve" || r.URL.Query().Get("type") != "A" ||
		r.Header.Get("Accept") != "application/dns-json" || !known {
		http.Error(w, "unexpected query", http.StatusBadRequest)
		return
	}

	answer := fmt.Sprintf(`{"Status":0,"TC":false,"Question":[{"name":"%s.","type":1}],`+
		`"Answer":[{"name":"%s.","type":1,"TTL":300,"data":"%s"}]}`, name, name, ip)

	w.Header().Set("Content-Type", "application/dns-json")
	w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
	_, _ = io.WriteString(w, answer)

	// The client, not this server, then ends the connection, once it has read the whole answer.
	if lingering {
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
}

func (n *internet) open(c control.LabCapability) (labruntime.Stream, error) {
	destination := intendedDestination(c)

	n.mu.Lock()
	addr, dialed := n.sites[destination]
	closeHold, closing := n.closeHold, n.closing
	n.mu.Unlock()

	if destination == dohDestination {
		if n.dohDown.Load() {
			return nil, labruntime.Errorf(labruntime.CodeRuntimeUnavailable, "destination unreachable")
		}

		addr, dialed = n.doh, true
	}

	stream := newEchoStream()

	if dialed {
		conn, err := net.Dial("tcp4", addr)
		if err != nil {
			return nil, err
		}

		stream = &dialedStream{TCPConn: conn.(*net.TCPConn), done: make(chan struct{})}
	}

	var carried labruntime.Stream = carriedStream{Stream: stream, count: func(written, read int) {
		n.mu.Lock()
		defer n.mu.Unlock()

		sum := n.carried[destination]
		n.carried[destination] = [2]int64{sum[0] + int64(written), sum[1] + int64(read)}
	}}

	if destination == dohDestination && closeHold != nil {
		carried = heldClose{Stream: carried, hold: closeHold, closing: closing}
	}

	return carried, nil
}

type heldClose struct {
	labruntime.Stream
	hold    <-chan struct{}
	closing chan<- struct{}
}

func (s heldClose) Close() error {
	select {
	case s.closing <- struct{}{}:
	default:
	}

	<-s.hold

	return s.Stream.Close()
}

type carriedStream struct {
	labruntime.Stream
	count func(written, read int)
}

func (s carriedStream) Read(p []byte) (int, error) {
	n, err := s.Stream.Read(p)
	s.count(0, n)

	return n, err
}

func (s carriedStream) Write(p []byte) (int, error) {
	n, err := s.Stream.Write(p)
	s.count(n, 0)

	return n, err
}

func intendedDestination(c control.LabCapability) netip.AddrPort {
	return netip.AddrPortFrom(netip.MustParseAddr(c.Claims.Intent.DestinationIPv4), c.Claims.Intent.DestinationPort)
}

func signedStream(destination netip.AddrPort, holdID string) string {
	return destination.String() + " for " + holdID
}

func signedStreams(streams []control.LabCapability) []string {
	out := []string{}
	for _, c := range streams {
		out = append(out, signedStream(intendedDestination(c), c.Claims.Intent.ReservationID))
	}

	return out
}

func echoByName(t *testing.T, addr string, served control.EndpointCredentials, name string, payload []byte) {
	t.Helper()

	answer, err := socksConnectName(addr, served, name, 443)
	if back := relayed(t, answer, err, payload); !bytes.Equal(back, payload) {
		t.Fatalf("%s: %d of %d bytes echoed", name, len(back), len(payload))
	}
}

// A name goes to dns.google over a stream signed for the hold and verified against the test CA,
// then the CONNECT to its answer over another; the route keeps the answer, and the endpoint counts
// both streams' bytes as the runtime carried them.
func TestHostnameConnectThroughTheServedListener(t *testing.T) {
	n := newInternet(t)
	f := newListenFixture(t)
	n.answer("echo.example.com", "93.184.216.40")
	n.serve(t, f)

	if err := f.start(); err != nil {
		t.Fatal(err)
	}

	served, addr := f.credentials(t, f.endpointID), loopbackAddr(f.port)
	answered := netip.MustParseAddrPort("93.184.216.40:443")

	for i, want := range [][]string{
		{signedStream(dohDestination, f.holdID), signedStream(answered, f.holdID)},
		{signedStream(answered, f.holdID)},
	} {
		_, before := f.rt.recorded(0)

		echoByName(t, addr, served, "echo.example.com", bytes.Repeat([]byte("by name"), 1000*(i+1)))

		if _, streams := f.rt.recorded(0); !slices.Equal(signedStreams(streams[len(before):]), want) {
			t.Fatalf("client %d: streams %v, want %v", i, signedStreams(streams[len(before):]), want)
		}
	}

	if got := n.asked(); !slices.Equal(got, []string{"echo.example.com"}) {
		t.Fatalf("queries %v", got)
	}

	if dns := n.bytes(dohDestination); dns[0] == 0 || dns[1] == 0 {
		t.Fatalf("the DNS stream carried %v", dns)
	}

	var got, want labops.ProxyMetricsView
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		total := n.total()
		want = labops.ProxyMetricsView{Accepted: 2, BytesSent: total[0], BytesReceived: total[1]}

		if metrics := f.item(t, Snapshot{}).Metrics; metrics != nil {
			if got = *metrics; got == want {
				break
			}
		}
	}

	if got != want {
		t.Fatalf("metrics %+v, want %+v", got, want)
	}
}

// forbidHostResolver stands in for the host's resolver, which knows every name these tests use, and
// counts each use.
func forbidHostResolver(t *testing.T) *atomic.Int64 {
	used := &atomic.Int64{}
	previous := net.DefaultResolver

	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		used.Add(1)
		return nil, errors.New("proxied names never reach the host resolver")
	}}
	t.Cleanup(func() { net.DefaultResolver = previous })

	return used
}

// Each refusal is the CONNECT's general failure, after the one DNS stream and before any other, with
// no fallback to the host's resolver. An untrusted certificate is refused in the handshake.
func TestHostnameRefusals(t *testing.T) {
	cases := []struct {
		name       string
		refuse     func(n *internet)
		handshakes int64
		queries    int
	}{
		{"dns.google's certificate from an untrusted CA", func(n *internet) { n.foreign.Store(true) }, 1, 0},
		{"a private address", func(n *internet) { n.answer("example.com", "10.0.0.5") }, 1, 1},
		{"a reserved address", func(n *internet) { n.answer("example.com", "198.51.100.7") }, 1, 1},
		{"the probe source", func(n *internet) { n.answer("example.com", control.LabProbeIPv4) }, 1, 1},
		{"the probe's ident pin", func(n *internet) { n.answer("example.com", "9.9.9.9") }, 1, 1},
		{"the DNS stream fails to open", func(n *internet) { n.dohDown.Store(true) }, 0, 0},
		{"dns.google refuses the query", func(n *internet) { n.refuseQueries(http.StatusServiceUnavailable) }, 1, 1},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// First, so it is restored only after the listener has stopped.
			hostResolver := forbidHostResolver(t)

			n := newInternet(t)
			f := newListenFixture(t)
			n.answer("example.com", "93.184.216.34")
			c.refuse(n)
			n.serve(t, f)

			if err := f.start(); err != nil {
				t.Fatal(err)
			}

			answer, err := socksConnectName(loopbackAddr(f.port), f.credentials(t, f.endpointID), "example.com", 443)
			if err != nil || answer != (socksAnswer{reply: 1}) {
				t.Fatalf("%+v %v", answer, err)
			}

			if _, streams := f.rt.recorded(0); !slices.Equal(signedStreams(streams),
				[]string{signedStream(dohDestination, f.holdID)}) {
				t.Fatalf("streams %v", signedStreams(streams))
			}

			if got := n.asked(); len(got) != c.queries {
				t.Fatalf("queries %v", got)
			}

			if got := n.handshakes.Load(); got != c.handshakes {
				t.Fatalf("%d handshakes with dns.google", got)
			}

			if used := hostResolver.Load(); used != 0 {
				t.Fatalf("the host resolver was used %d times", used)
			}
		})
	}
}

// A route its endpoint may no longer use signs no stream, neither for a name it already knows nor for
// one it would ask dns.google about; the endpoint goes on serving.
func TestHostnameRefusedOnAnInvalidRoute(t *testing.T) {
	cases := []struct {
		name       string
		invalidate func(t *testing.T, f *listenFixture)
	}{
		{"the hold released by labops", func(t *testing.T, f *listenFixture) {
			session := &labops.Session{Deps: f.engine.deps, DataDir: f.dataDir, Provider: f.rt, Ctx: context.Background()}

			released, err := session.ReleaseEgress(f.holdID)
			if err != nil || !released.RevokedLease.GenerationRetired {
				t.Fatalf("%+v %v", released, err)
			}

			if holds := f.holds(t); len(holds) != 0 {
				t.Fatalf("holds %+v", holds)
			}
		}},
		{"the helper that holds it restarted", func(t *testing.T, f *listenFixture) {
			f.rt.update(func(r *listenRuntime) { r.info.HelperID = "helper_00000000000000000000000000000002" })
		}},
		{"the endpoint's binding changed", func(t *testing.T, f *listenFixture) {
			if _, err := control.UpdateRuntimeState(f.dataDir, func(s *control.RuntimeState) error {
				binding, _ := s.Binding(f.profileID)
				binding.Namespace = "egresslab-lab-00000000000000f1"

				return s.SetBinding(binding)
			}); err != nil {
				t.Fatal(err)
			}
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := newInternet(t)
			f := newListenFixture(t)
			n.answer("echo.example.com", "93.184.216.40")
			n.answer("other.example.com", "93.184.216.41")
			n.serve(t, f)

			if err := f.start(); err != nil {
				t.Fatal(err)
			}

			served, addr := f.credentials(t, f.endpointID), loopbackAddr(f.port)
			echoByName(t, addr, served, "echo.example.com", []byte("before"))

			c.invalidate(t, f)

			_, before := f.rt.recorded(0)
			queries := n.asked()

			for _, name := range []string{"echo.example.com", "other.example.com"} {
				if answer, err := socksConnectName(addr, served, name, 443); err != nil || answer != (socksAnswer{reply: 2}) {
					t.Fatalf("%s: %+v %v", name, answer, err)
				}
			}

			if _, streams := f.rt.recorded(0); len(streams) != len(before) {
				t.Fatalf("streams after it %v", signedStreams(streams[len(before):]))
			}

			if got := n.asked(); !slices.Equal(got, queries) {
				t.Fatalf("queries %v", got)
			}

			if !portListening(f.port) {
				t.Fatal("the endpoint stopped serving")
			}
		})
	}
}

func (f *recoveringFixture) replacedHold(t *testing.T) string {
	t.Helper()

	holds := f.holds(t)
	if len(holds) != 1 || holds[0].ID == f.holdID {
		skipIfClockStepped(t, f.began, f.logged.String())
		t.Fatalf("holds %+v", holds)
	}

	return holds[0].ID
}

// A client that has its DNS answer when the lab faults, and reaches its CONNECT only once the drain
// ended it, stays on the route it found: nothing of it is signed for the recovery's hold.
func TestHostnameClientBetweenDNSAndConnectAcrossARecovery(t *testing.T) {
	n := newInternet(t)
	f := newRecoveringFixture(t, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 3})
	n.answer("held.example.com", "93.184.216.50")
	n.answer("after.example.com", "93.184.216.51")
	n.serve(t, f.listenFixture)
	f.engine.drainWait = 10 * time.Second
	f.startBoth(t)

	type result struct {
		answer socksAnswer
		err    error
	}

	served := f.credentials(t, f.endpointID)
	closing := n.holdDNSCloses()
	done := make(chan result, 1)

	go func() {
		answer, err := socksConnectName(loopbackAddr(f.port), served, "held.example.com", 443)
		done <- result{answer, err}
	}()

	select {
	case <-closing:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out: the held client's DNS stream")
	}

	if got := n.asked(); !slices.Equal(got, []string{"held.example.com"}) {
		t.Fatalf("queries %v", got)
	}

	// The recovery waits for the held client: it is let go once the drain has ended the route's clients.
	drained, leave := f.joinRoute(t, f.endpointID)

	f.rt.fault()
	awaitClosed(t, "the drain", drained.Done())
	leave()
	n.release()

	f.awaitEvent(t, EventRouteReplaced)

	replaced := f.replacedHold(t)

	var got result
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out: the held client")
	}

	if got.answer.conn != nil {
		_ = got.answer.conn.Close()
		t.Fatal("the held client got a tunnel")
	}

	// The client is answered when its connection ends, at the drain; its CONNECT comes after.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if metrics := f.itemOf(t, f.endpointID, Snapshot{}).Metrics; metrics != nil && metrics.ActiveConnections == 0 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("timed out: the held client's CONNECT")
		}
	}

	for _, c := range []struct {
		id   string
		port int
	}{{f.endpointID, f.port}, {f.second, f.secondPort}} {
		echoByName(t, loopbackAddr(c.port), f.credentials(t, c.id), "after.example.com", []byte("after the recovery"))
	}

	// The held client's CONNECT is signed for the faulted hold, still held while the drain waits for it.
	held, after := netip.MustParseAddrPort("93.184.216.50:443"), netip.MustParseAddrPort("93.184.216.51:443")
	want := []string{signedStream(dohDestination, f.holdID), signedStream(held, f.holdID),
		signedStream(dohDestination, replaced), signedStream(after, replaced),
		signedStream(dohDestination, replaced), signedStream(after, replaced)}

	if _, streams := f.rt.recorded(0); !slices.Equal(signedStreams(streams), want) {
		t.Fatalf("streams %v, want %v", signedStreams(streams), want)
	}
}

// A recovery's route starts with no DNS answer: a name the old route kept is asked again, over a
// stream signed for the new hold.
func TestDNSCacheEndsWithItsRoute(t *testing.T) {
	n := newInternet(t)
	f := newRecoveringFixture(t, labops.RecoveryPolicy{Enabled: true, SameIP: true, MaxAttempts: 3})
	n.answer("cached.example.com", "93.184.216.60")
	n.serve(t, f.listenFixture)
	f.startBoth(t)

	served, addr := f.credentials(t, f.endpointID), loopbackAddr(f.port)
	answered := netip.MustParseAddrPort("93.184.216.60:443")

	echoByName(t, addr, served, "cached.example.com", []byte("first"))
	echoByName(t, addr, served, "cached.example.com", []byte("cached"))

	want := []string{signedStream(dohDestination, f.holdID), signedStream(answered, f.holdID),
		signedStream(answered, f.holdID)}

	if _, streams := f.rt.recorded(0); !slices.Equal(signedStreams(streams), want) || len(n.asked()) != 1 {
		t.Fatalf("before the fault: streams %v, queries %v", signedStreams(streams), n.asked())
	}

	f.rt.fault()
	f.awaitEvent(t, EventRouteReplaced)

	replaced := f.replacedHold(t)

	echoByName(t, addr, served, "cached.example.com", []byte("after the recovery"))

	want = append(want, signedStream(dohDestination, replaced), signedStream(answered, replaced))

	if _, streams := f.rt.recorded(0); !slices.Equal(signedStreams(streams), want) || len(n.asked()) != 2 {
		t.Fatalf("streams %v, want %v; queries %v", signedStreams(streams), want, n.asked())
	}
}
