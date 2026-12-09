package socks5

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testUser = "user0123"
	testPass = "pass0123456789"
)

type tcpStream struct{ *net.TCPConn }

func (s tcpStream) BoundAddr() netip.AddrPort { return netip.MustParseAddrPort("10.0.0.2:40000") }

// echoServer echoes until the client half-closes, then closes.
func echoServer(t *testing.T) string {
	t.Helper()

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()

	return l.Addr().String()
}

type harness struct {
	dialed  atomic.Int32
	target  atomic.Value
	dialErr error
	delay   time.Duration // before the dial answers
	echo    string
	done    chan error
	cancel  context.CancelFunc
	resolve ResolveFunc // nil: domain names refused, as ServeConn does

	httpConnect      bool
	noAuthentication bool
}

func serve(t *testing.T, h *harness) *net.TCPConn {
	t.Helper()

	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.done = make(chan error, 1)
	t.Cleanup(cancel)

	dial := func(ctx context.Context, destination netip.AddrPort) (Stream, error) {
		h.dialed.Add(1)
		h.target.Store(destination)
		time.Sleep(h.delay)

		if h.dialErr != nil {
			return nil, h.dialErr
		}

		c, err := net.Dial("tcp4", h.echo)
		if err != nil {
			return nil, err
		}

		return tcpStream{c.(*net.TCPConn)}, nil
	}

	go func() {
		c, err := l.AcceptTCP()
		if err != nil {
			h.done <- err
			return
		}

		if h.httpConnect {
			if h.noAuthentication {
				h.done <- ServeLocalHTTPConnectWithoutAuthentication(ctx, c, dial, h.resolve)
				return
			}
			h.done <- ServeHTTPConnect(ctx, c, testUser, testPass, dial, h.resolve)
			return
		}

		if h.noAuthentication {
			h.done <- ServeLocalConnWithoutAuthentication(ctx, c, dial, h.resolve)
			return
		}
		if h.resolve == nil {
			h.done <- ServeConn(ctx, c, testUser, testPass, dial)
			return
		}

		h.done <- ServeConnWithResolver(ctx, c, testUser, testPass, dial, h.resolve)
	}()

	client, err := net.DialTCP("tcp4", nil, l.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	_ = client.SetDeadline(time.Now().Add(10 * time.Second))

	return client
}

func TestLocalProxyWithoutAuthentication(t *testing.T) {
	for _, protocol := range []string{"SOCKS5", "HTTP CONNECT"} {
		t.Run(protocol, func(t *testing.T) {
			h := &harness{echo: echoServer(t), noAuthentication: true, httpConnect: protocol == "HTTP CONNECT"}
			c := serve(t, h)
			if h.httpConnect {
				if _, err := io.WriteString(c, connectHead("93.184.216.34:443")); err != nil {
					t.Fatal(err)
				}
				if head := readHead(t, c); !strings.HasPrefix(head, "HTTP/1.1 200 ") {
					t.Fatalf("unexpected response %q", head)
				}
			} else {
				if _, err := c.Write([]byte{5, 1, 0}); err != nil {
					t.Fatal(err)
				}
				expect(t, c, []byte{5, 0})
				if _, err := c.Write([]byte{5, 1, 0, 1, 93, 184, 216, 34, 1, 187}); err != nil {
					t.Fatal(err)
				}
				expect(t, c, []byte{5, 0, 0, 1, 10, 0, 0, 2, 0x9c, 0x40})
			}
			if _, err := io.WriteString(c, "local proxy"); err != nil {
				t.Fatal(err)
			}
			expect(t, c, []byte("local proxy"))
			if err := c.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadAll(c); err != nil {
				t.Fatal(err)
			}
			if err := <-h.done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// endAfterRefusal closes the client's side once it has read the refusal, as a client does, so that
// the server stops draining at once rather than after refuseLinger.
func endAfterRefusal(c *net.TCPConn, h *harness) error {
	_ = c.CloseWrite()
	return <-h.done
}

func expect(t *testing.T, c net.Conn, want []byte) {
	t.Helper()

	got := make([]byte, len(want))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %v (%v), want %v", got, err, want)
	}
}

func login(t *testing.T, c net.Conn, user, pass string) {
	t.Helper()

	if _, err := c.Write([]byte{5, 1, 2}); err != nil {
		t.Fatal(err)
	}

	expect(t, c, []byte{5, 2})

	msg := append([]byte{1, byte(len(user))}, user...)
	msg = append(msg, byte(len(pass)))
	msg = append(msg, pass...)

	if _, err := c.Write(msg); err != nil {
		t.Fatal(err)
	}
}

func connectRequest(destination netip.AddrPort) []byte {
	ip := destination.Addr().As4()
	msg := []byte{5, 1, 0, 1, ip[0], ip[1], ip[2], ip[3], 0, 0}
	binary.BigEndian.PutUint16(msg[8:], destination.Port())

	return msg
}

func TestConnectRelaysThroughDialFunc(t *testing.T) {
	h := &harness{echo: echoServer(t)}
	c := serve(t, h)

	login(t, c, testUser, testPass)
	expect(t, c, []byte{1, 0})

	if _, err := c.Write(connectRequest(netip.MustParseAddrPort("93.184.216.34:443"))); err != nil {
		t.Fatal(err)
	}

	expect(t, c, []byte{5, 0, 0, 1, 10, 0, 0, 2, 0x9c, 0x40})

	if target, _ := h.target.Load().(netip.AddrPort); target.String() != "93.184.216.34:443" {
		t.Fatalf("dialed %v", target)
	}

	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}

	expect(t, c, []byte("hello"))

	// A half-close reaches the destination, whose close comes back.
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if rest, err := io.ReadAll(c); err != nil || len(rest) != 0 {
		t.Fatalf("unexpected tail: %q %v", rest, err)
	}

	if err := <-h.done; err != nil {
		t.Fatal(err)
	}
}

func TestFragmentedGreeting(t *testing.T) {
	h := &harness{echo: echoServer(t)}
	c := serve(t, h)

	request := []byte{5, 1, 2, 1, byte(len(testUser))}
	request = append(request, testUser...)
	request = append(request, byte(len(testPass)))
	request = append(request, testPass...)

	go func() {
		for _, b := range request {
			_, _ = c.Write([]byte{b})
			time.Sleep(2 * time.Millisecond)
		}
	}()

	expect(t, c, []byte{5, 2})
	expect(t, c, []byte{1, 0})
}

func TestRefusals(t *testing.T) {
	for name, tt := range map[string]struct {
		user, pass string
		methods    []byte
		request    []byte
		dialErr    error
		want       []byte
	}{
		"wrong password":     {testUser, "wrong", nil, nil, nil, []byte{1, 1}},
		"wrong user":         {"other", testPass, nil, nil, nil, []byte{1, 1}},
		"no authentication":  {"", "", []byte{5, 1, 0}, nil, nil, []byte{5, 255}},
		"BIND":               {testUser, testPass, nil, []byte{5, 2, 0, 1, 93, 184, 216, 34, 1, 187}, nil, []byte{5, 7}},
		"UDP ASSOCIATE":      {testUser, testPass, nil, []byte{5, 3, 0, 1, 93, 184, 216, 34, 1, 187}, nil, []byte{5, 7}},
		"domain name":        {testUser, testPass, nil, []byte{5, 1, 0, 3, 11}, nil, []byte{5, 8}},
		"IPv6":               {testUser, testPass, nil, []byte{5, 1, 0, 4}, nil, []byte{5, 8}},
		"port zero":          {testUser, testPass, nil, []byte{5, 1, 0, 1, 93, 184, 216, 34, 0, 0}, nil, []byte{5, 2}},
		"destination denied": {testUser, testPass, nil, connectRequest(netip.MustParseAddrPort("1.1.1.1:443")), ErrNotAllowed, []byte{5, 2}},
		"dial failed":        {testUser, testPass, nil, connectRequest(netip.MustParseAddrPort("93.184.216.34:443")), errors.New("worker failed"), []byte{5, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			h := &harness{echo: echoServer(t), dialErr: tt.dialErr}
			c := serve(t, h)

			if tt.methods != nil {
				if _, err := c.Write(tt.methods); err != nil {
					t.Fatal(err)
				}

				expect(t, c, tt.want)
			} else {
				login(t, c, tt.user, tt.pass)

				if tt.request == nil {
					expect(t, c, tt.want)
				} else {
					expect(t, c, []byte{1, 0})

					if _, err := c.Write(tt.request); err != nil {
						t.Fatal(err)
					}

					expect(t, c, tt.want)
				}
			}

			if err := endAfterRefusal(c, h); err == nil {
				t.Fatal("refusal reported success")
			}

			if tt.dialErr == nil && h.dialed.Load() != 0 {
				t.Fatal("a refused request was dialed")
			}
		})
	}
}

func TestShutdownClosesStream(t *testing.T) {
	h := &harness{echo: echoServer(t)}
	c := serve(t, h)

	login(t, c, testUser, testPass)
	expect(t, c, []byte{1, 0})

	if _, err := c.Write(connectRequest(netip.MustParseAddrPort("93.184.216.34:443"))); err != nil {
		t.Fatal(err)
	}

	expect(t, c, []byte{5, 0, 0, 1, 10, 0, 0, 2, 0x9c, 0x40})

	h.cancel()

	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream outlived its context")
	}

	if _, err := io.ReadAll(c); err != nil && !errors.Is(err, net.ErrClosed) {
		var opErr *net.OpError
		if !errors.As(err, &opErr) {
			t.Fatal(err)
		}
	}
}

type endingStream struct {
	tcpStream
	done chan struct{}
}

func (s endingStream) Done() <-chan struct{} { return s.done }

func connectThrough(t *testing.T, dial DialFunc) (*net.TCPConn, chan error) {
	t.Helper()

	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	done := make(chan error, 1)

	go func() {
		c, err := l.AcceptTCP()
		if err != nil {
			done <- err
			return
		}

		done <- ServeConn(context.Background(), c, testUser, testPass, dial)
	}()

	c, err := net.DialTCP("tcp4", nil, l.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	_ = c.SetDeadline(time.Now().Add(10 * time.Second))

	login(t, c, testUser, testPass)
	expect(t, c, []byte{1, 0})

	if _, err := c.Write(connectRequest(netip.MustParseAddrPort("93.184.216.34:443"))); err != nil {
		t.Fatal(err)
	}

	expect(t, c, []byte{5, 0, 0, 1, 10, 0, 0, 2, 0x9c, 0x40})

	return c, done
}

func TestStreamEndClosesClient(t *testing.T) {
	echo := echoServer(t)
	ended := make(chan struct{})

	_, done := connectThrough(t, func(context.Context, netip.AddrPort) (Stream, error) {
		c, err := net.Dial("tcp4", echo)
		if err != nil {
			return nil, err
		}

		return endingStream{tcpStream{c.(*net.TCPConn)}, ended}, nil
	})

	close(ended)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("an ended stream kept the client")
	}
}

func TestIdleClientAfterDestinationFin(t *testing.T) {
	saved := uploadIdleAfterFin
	uploadIdleAfterFin = 300 * time.Millisecond
	t.Cleanup(func() { uploadIdleAfterFin = saved })

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()

		_, _ = c.Write([]byte("bye"))
		_ = c.(*net.TCPConn).CloseWrite()
		_, _ = io.Copy(io.Discard, c)
	}()

	c, done := connectThrough(t, func(context.Context, netip.AddrPort) (Stream, error) {
		conn, err := net.Dial("tcp4", l.Addr().String())
		if err != nil {
			return nil, err
		}

		return tcpStream{conn.(*net.TCPConn)}, nil
	})

	if data, err := io.ReadAll(c); err != nil || string(data) != "bye" {
		t.Fatalf("download: %q %v", data, err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("an idle client held the connection after the destination finished")
	}
}

// destinationAfterClientFin serves one connection: it reads the client's side to its end, then
// sends one byte per gap, count times, and keeps its side open for hold or until the test ends.
func destinationAfterClientFin(t *testing.T, count int, gap, hold time.Duration) DialFunc {
	t.Helper()

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ended := make(chan struct{})
	t.Cleanup(func() {
		close(ended)
		_ = l.Close()
	})

	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()

		_, _ = io.Copy(io.Discard, c)

		for range count {
			time.Sleep(gap)

			if _, err := c.Write([]byte{'x'}); err != nil {
				return
			}
		}

		select {
		case <-time.After(hold):
		case <-ended:
		}
	}()

	return func(context.Context, netip.AddrPort) (Stream, error) {
		conn, err := net.Dial("tcp4", l.Addr().String())
		if err != nil {
			return nil, err
		}

		return tcpStream{conn.(*net.TCPConn)}, nil
	}
}

func TestSilentDestinationAfterClientFin(t *testing.T) {
	saved := downloadIdleAfterFin
	downloadIdleAfterFin = 300 * time.Millisecond
	t.Cleanup(func() { downloadIdleAfterFin = saved })

	c, done := connectThrough(t, destinationAfterClientFin(t, 0, 0, time.Minute))

	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a silent destination held the stream after the client finished")
	}
}

// blockedFinStream forwards like tcpStream, but its FIN waits until the stream is closed, as a FIN
// behind a full upload pipe does.
type blockedFinStream struct {
	tcpStream
	closed chan struct{}
	once   *sync.Once
}

func (s blockedFinStream) CloseWrite() error {
	<-s.closed
	return net.ErrClosed
}

func (s blockedFinStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	return s.tcpStream.Close()
}

func TestSilentDestinationAfterBlockedFin(t *testing.T) {
	saved := downloadIdleAfterFin
	downloadIdleAfterFin = 300 * time.Millisecond
	t.Cleanup(func() { downloadIdleAfterFin = saved })

	dial := destinationAfterClientFin(t, 0, 0, time.Minute)

	c, done := connectThrough(t, func(ctx context.Context, to netip.AddrPort) (Stream, error) {
		stream, err := dial(ctx, to)
		if err != nil {
			return nil, err
		}

		return blockedFinStream{stream.(tcpStream), make(chan struct{}), &sync.Once{}}, nil
	})

	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a blocked FIN kept the stream")
	}
}

// 12 bytes 100 ms apart outlast a 1 s bound that each byte rearms.
func TestSendingDestinationAfterClientFin(t *testing.T) {
	saved := downloadIdleAfterFin
	downloadIdleAfterFin = time.Second
	t.Cleanup(func() { downloadIdleAfterFin = saved })

	c, done := connectThrough(t, destinationAfterClientFin(t, 12, 100*time.Millisecond, 0))

	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if data, err := io.ReadAll(c); err != nil || string(data) != "xxxxxxxxxxxx" {
		t.Fatalf("download after the client finished: %q %v", data, err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the relay did not end after the destination finished")
	}
}

func TestSilentDestinationBothSidesOpen(t *testing.T) {
	saved := downloadIdleAfterFin
	downloadIdleAfterFin = 200 * time.Millisecond
	t.Cleanup(func() { downloadIdleAfterFin = saved })

	c, done := connectThrough(t, destinationAfterClientFin(t, 0, 0, time.Minute))

	select {
	case err := <-done:
		t.Fatalf("a silent destination was cut while the client was still open: %v", err)
	case <-time.After(time.Second):
	}

	// Ended here, not by the cleanup, which restores the bound the relay reads.
	_ = c.Close()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay outlived its client")
	}
}

func TestReplyAfterASlowDial(t *testing.T) {
	saved := handshakeTimeout
	handshakeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { handshakeTimeout = saved })

	destination := netip.MustParseAddrPort("93.184.216.34:443")

	for _, httpConnect := range []bool{false, true} {
		for _, dialErr := range []error{nil, errors.New("unreachable")} {
			h := &harness{echo: echoServer(t), dialErr: dialErr, delay: 500 * time.Millisecond, httpConnect: httpConnect}
			c := serve(t, h)

			if httpConnect {
				if _, err := io.WriteString(c, connectHead(destination.String(), basicAuth(testUser, testPass))); err != nil {
					t.Fatal(err)
				}

				want := "HTTP/1.1 200 Connection established\r\n\r\n"
				if dialErr != nil {
					want = "HTTP/1.1 502 Bad Gateway\r\n"
				}

				if head := readHead(t, c); !strings.HasPrefix(head, want) {
					t.Fatalf("http, dial error %v: answered %q", dialErr, head)
				}
			} else {
				login(t, c, testUser, testPass)
				expect(t, c, []byte{1, 0})

				if _, err := c.Write(connectRequest(destination)); err != nil {
					t.Fatal(err)
				}

				code := byte(0)
				if dialErr != nil {
					code = 1
				}

				expect(t, c, []byte{5, code})
			}

			_ = c.Close()

			if err := <-h.done; (err == nil) != (dialErr == nil) {
				t.Fatalf("http %v, dial error %v: served with %v", httpConnect, dialErr, err)
			}
		}
	}
}

func TestSilentClientAfterAuthentication(t *testing.T) {
	saved := authenticationTimeout
	authenticationTimeout = 500 * time.Millisecond
	t.Cleanup(func() { authenticationTimeout = saved })

	greet := func(t *testing.T, c *net.TCPConn, noAuthentication bool) {
		t.Helper()
		if noAuthentication {
			if _, err := c.Write([]byte{5, 1, 0}); err != nil {
				t.Fatal(err)
			}
			expect(t, c, []byte{5, 0})
			return
		}
		login(t, c, testUser, testPass)
		expect(t, c, []byte{1, 0})
	}

	for _, noAuthentication := range []bool{true, false} {
		h := &harness{echo: echoServer(t), noAuthentication: noAuthentication}
		c := serve(t, h)
		started := time.Now()
		greet(t, c, noAuthentication)

		select {
		case err := <-h.done:
			if err == nil || time.Since(started) > 2*time.Second {
				t.Fatalf("no authentication %v: a silent client ended after %v with %v", noAuthentication, time.Since(started), err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no authentication %v: a silent client held its slot", noAuthentication)
		}

		// Once the request is read, the dial and the reply have handshakeTimeout.
		h = &harness{echo: echoServer(t), noAuthentication: noAuthentication, delay: 2 * authenticationTimeout}
		c = serve(t, h)
		greet(t, c, noAuthentication)

		if _, err := c.Write(connectRequest(netip.MustParseAddrPort("93.184.216.34:443"))); err != nil {
			t.Fatal(err)
		}

		expect(t, c, []byte{5, 0})
		_ = c.Close()
		<-h.done
	}
}
