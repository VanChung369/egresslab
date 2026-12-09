package labops

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
	"github.com/VanChung369/egresslab/services/controller/internal/socks5"
)

type echoStream struct{}

func (echoStream) Close() error                { return nil }
func (echoStream) CloseWrite() error           { return nil }
func (echoStream) BoundAddr() netip.AddrPort   { return netip.AddrPort{} }
func (echoStream) Read(p []byte) (int, error)  { return copy(p, "pong!"), nil }
func (echoStream) Write(p []byte) (int, error) { return len(p), nil }

// What a client sends is written to the tunnel (sent, the upload); what the tunnel answers is read
// for the client (received, the download), a runtime stream's too.
func TestCountStreamDirections(t *testing.T) {
	metrics := &ProxyMetrics{}

	for _, stream := range []socks5.Stream{echoStream{}, endingEcho{done: make(chan struct{}), exited: make(chan struct{})}} {
		counted := countStream(stream, metrics)
		_, _ = counted.Write([]byte("abc"))
		_, _ = counted.Read(make([]byte, 16))
	}

	if view := metrics.View(); view.BytesSent != 6 || view.BytesReceived != 10 {
		t.Fatalf("%+v", view)
	}
}

func TestProxyListenerCountsItsClients(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}

	metrics := &ProxyMetrics{}
	route := &ProxyRoute{ReservationID: "reservation_one", Clients: NewRouteClients()}
	inside := make(chan struct{})
	release := make(chan struct{})

	p := &ProxyListener{
		listener:    listener,
		credentials: control.EndpointCredentials{Username: "user", Password: "pass"},
		route:       func() *ProxyRoute { return route },
		metrics:     metrics,
		handlers: func(current *ProxyRoute) (socks5.DialFunc, socks5.ResolveFunc) {
			return func(context.Context, netip.AddrPort) (socks5.Stream, error) {
				return countedStream{Stream: echoStream{}, metrics: metrics}, nil
			}, nil
		},
		serveConn: func(ctx context.Context, conn *net.TCPConn, _, _ string, dial socks5.DialFunc, _ socks5.ResolveFunc) error {
			defer conn.Close()

			var first [1]byte
			if _, err := conn.Read(first[:]); err != nil || first[0] == 'x' {
				return errors.New("refused")
			}

			stream, err := dial(ctx, netip.MustParseAddrPort("192.0.2.1:443"))
			if err != nil {
				return err
			}

			_, _ = stream.Write([]byte("ping"))
			_, _ = stream.Read(make([]byte, 16))

			inside <- struct{}{}
			<-release

			return nil
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)

	go func() { served <- p.Serve(ctx, nil) }()

	client := func(first string) {
		conn, err := net.Dial("tcp4", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })

		if _, err := conn.Write([]byte(first)); err != nil {
			t.Fatal(err)
		}
	}

	client("o")
	<-inside

	if got := p.Metrics(); got.ActiveConnections != 1 || got.Accepted != 1 || got.BytesSent != 4 || got.BytesReceived != 5 ||
		route.Clients.Count() != 1 {
		t.Fatalf("while served: %+v, route clients %d", got, route.Clients.Count())
	}

	close(release)
	client("x")

	deadline := time.Now().Add(5 * time.Second)
	for p.Metrics().Failures != 1 || p.Metrics().ActiveConnections != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("after: %+v", p.Metrics())
		}

		time.Sleep(5 * time.Millisecond)
	}

	if got := p.Metrics(); got.Accepted != 2 || route.Clients.Count() != 0 {
		t.Fatalf("after: %+v, route clients %d", got, route.Clients.Count())
	}

	cancel()

	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

func TestAnEndedRouteEndsItsClients(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}

	route := &ProxyRoute{ReservationID: "reservation_one", Clients: NewRouteClients()}
	routed := make(chan bool, 2)
	ended := make(chan error, 2)

	p := &ProxyListener{
		listener:    listener,
		credentials: control.EndpointCredentials{Username: "user", Password: "pass"},
		route:       func() *ProxyRoute { return route },
		metrics:     &ProxyMetrics{},
		handlers: func(current *ProxyRoute) (socks5.DialFunc, socks5.ResolveFunc) {
			routed <- current != nil
			return nil, nil
		},
		serveConn: func(ctx context.Context, conn *net.TCPConn, _, _ string, _ socks5.DialFunc, _ socks5.ResolveFunc) error {
			defer conn.Close()
			<-ctx.Done()
			ended <- ctx.Err()

			return nil
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)

	go func() { served <- p.Serve(ctx, nil) }()

	connect := func() {
		conn, err := net.Dial("tcp4", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}

	connect()

	if !<-routed {
		t.Fatal("a client of an open route was refused it")
	}

	route.Clients.Close()
	connect()

	if <-routed {
		t.Fatal("a client joined a closed route")
	}

	route.Clients.End()

	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an ended route kept its client")
	}

	deadline := time.Now().Add(5 * time.Second)
	for route.Clients.Count() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("route clients %d", route.Clients.Count())
		}

		time.Sleep(5 * time.Millisecond)
	}

	cancel()

	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

type endingEcho struct {
	echoStream
	done, exited chan struct{}
}

func (e endingEcho) Done() <-chan struct{}   { return e.done }
func (endingEcho) ReadEndedByFin() bool      { return true }
func (e endingEcho) Exited() <-chan struct{} { return e.exited }

type acceptError struct{ temporary bool }

func (e acceptError) Error() string   { return "accept failed" }
func (e acceptError) Timeout() bool   { return false }
func (e acceptError) Temporary() bool { return e.temporary }

// failingAcceptor fails its first accepts with failures, as a listener out of descriptors does.
type failingAcceptor struct {
	*net.TCPListener
	failures chan error
}

func (a failingAcceptor) AcceptTCP() (*net.TCPConn, error) {
	select {
	case err := <-a.failures:
		return nil, err
	default:
		return a.TCPListener.AcceptTCP()
	}
}

func TestProxyListenerOutlivesATemporaryAcceptError(t *testing.T) {
	for _, temporary := range []bool{true, false} {
		listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}

		failures := make(chan error, 3)
		for range cap(failures) {
			failures <- acceptError{temporary: temporary}
		}

		served := make(chan struct{}, 1)
		p := &ProxyListener{
			listener: failingAcceptor{TCPListener: listener, failures: failures},
			route:    func() *ProxyRoute { return nil },
			metrics:  &ProxyMetrics{},
			handlers: func(*ProxyRoute) (socks5.DialFunc, socks5.ResolveFunc) { return nil, nil },
			serveConn: func(_ context.Context, conn *net.TCPConn, _, _ string, _ socks5.DialFunc, _ socks5.ResolveFunc) error {
				served <- struct{}{}
				return conn.Close()
			},
		}

		// Queued before Serve: the first accept that succeeds takes it.
		conn, err := net.Dial("tcp4", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		go func() { ended <- p.Serve(ctx, nil) }()

		if temporary {
			select {
			case <-served:
			case err := <-ended:
				t.Fatalf("a temporary accept error ended Serve: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("a client after temporary accept errors was not served")
			}
			cancel()
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
		} else {
			select {
			case err := <-ended:
				var failed acceptError
				if !errors.As(err, &failed) {
					t.Fatalf("a permanent accept error ended Serve with %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("a permanent accept error did not end Serve")
			}
			cancel()
		}
		_ = conn.Close()
	}
}

func TestCountedStreamKeepsItsEnd(t *testing.T) {
	var _ endingStream = (*labruntime.ProxyStream)(nil)

	done, exited := make(chan struct{}), make(chan struct{})

	ending, ok := countStream(endingEcho{done: done, exited: exited}, &ProxyMetrics{}).(endingStream)
	if !ok || ending.Done() != done || !ending.ReadEndedByFin() || ending.Exited() != exited {
		t.Fatal("the counted runtime stream lost its end")
	}

	if _, ok := countStream(echoStream{}, &ProxyMetrics{}).(interface{ Done() <-chan struct{} }); ok {
		t.Fatal("a stream without an end gained one")
	}
}
