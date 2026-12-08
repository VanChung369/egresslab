package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
	"github.com/VanChung369/egresslab/services/controller/internal/socks5"
)

// echoStream plays a destination that sends back each byte it gets twice, so the two directions' counts
// differ, and ends its side at the client's FIN, in place of helperctl's process.
type echoStream struct {
	r    *io.PipeReader
	w    *io.PipeWriter
	fin  atomic.Bool
	done chan struct{}
	once sync.Once
}

func newEchoStream() labruntime.Stream {
	r, w := io.Pipe()
	return &echoStream{r: r, w: w, done: make(chan struct{})}
}

func (s *echoStream) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err == io.EOF {
		s.fin.Store(true)
	}

	return n, err
}

func (s *echoStream) Write(p []byte) (int, error) {
	if _, err := s.w.Write(twice(p)); err != nil {
		return 0, err
	}

	return len(p), nil
}

func (s *echoStream) CloseWrite() error { return s.w.Close() }

func twice(p []byte) []byte {
	out := make([]byte, 0, 2*len(p))
	for _, b := range p {
		out = append(out, b, b)
	}

	return out
}

func (s *echoStream) Close() error {
	s.once.Do(func() { close(s.done) })
	_ = s.w.Close()

	return s.r.Close()
}

func (s *echoStream) BoundAddr() netip.AddrPort { return netip.MustParseAddrPort("10.0.0.2:40000") }
func (s *echoStream) Done() <-chan struct{}     { return s.done }
func (s *echoStream) ReadEndedByFin() bool      { return s.fin.Load() }
func (s *echoStream) Exited() <-chan struct{}   { return s.done }

// tunnelThrough opens a CONNECT to destination over the listener, past its reply.
func tunnelThrough(protocol, addr string, served control.EndpointCredentials, destination netip.AddrPort) (net.Conn, error) {
	c, err := net.DialTimeout("tcp4", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}

	_ = c.SetDeadline(time.Now().Add(20 * time.Second))

	fail := func(err error) (net.Conn, error) {
		_ = c.Close()
		return nil, err
	}

	if protocol == control.ProxyProtocolHTTPConnect {
		auth := base64.StdEncoding.EncodeToString([]byte(served.Username + ":" + served.Password))
		if _, err := fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", destination,
			destination, auth); err != nil {
			return fail(err)
		}

		// One byte at a time, so nothing past the header is read here.
		reader := bufio.NewReaderSize(c, 16)
		var header strings.Builder

		for !strings.HasSuffix(header.String(), "\r\n\r\n") {
			b, err := reader.ReadByte()
			if err != nil {
				return fail(err)
			}

			header.WriteByte(b)
		}

		if !strings.HasPrefix(header.String(), "HTTP/1.1 200") {
			return fail(fmt.Errorf("CONNECT answered %q", strings.SplitN(header.String(), "\r\n", 2)[0]))
		}

		return c, nil
	}

	user, pass := served.Username, served.Password
	auth := append([]byte{1, byte(len(user))}, user...)
	auth = append(append(auth, byte(len(pass))), pass...)
	ip := destination.Addr().As4()
	request := []byte{5, 1, 0, 1, ip[0], ip[1], ip[2], ip[3], byte(destination.Port() >> 8), byte(destination.Port())}
	reply := make([]byte, 2)

	for _, step := range []struct{ send, want []byte }{{[]byte{5, 1, 2}, []byte{5, 2}}, {auth, []byte{1, 0}}} {
		if _, err := c.Write(step.send); err != nil {
			return fail(err)
		}

		if _, err := io.ReadFull(c, reply); err != nil || !bytes.Equal(reply, step.want) {
			return fail(fmt.Errorf("handshake: %v %v", reply, err))
		}
	}

	if _, err := c.Write(request); err != nil {
		return fail(err)
	}

	answer := make([]byte, 10) // VER REP RSV ATYP, an IPv4 address and a port
	if _, err := io.ReadFull(c, answer); err != nil || answer[1] != 0 {
		return fail(fmt.Errorf("CONNECT answered %v %v", answer, err))
	}

	return c, nil
}

func TestListenProxyRequiresRouteTrafficInterfacePerStream(t *testing.T) {
	for _, tt := range []struct {
		name  string
		level int
		dials int
	}{
		{"monitor interface", control.LabRouteMonitorInterface, 0},
		{"route traffic interface", control.LabRouteTrafficInterface, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEndpointHarness(t)
			e.rt.info.Interface = tt.level
			e.rt.stream = newEchoStream
			hold := heldReservations(t, e.harness)[0]
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := &session{d: e.deps(), dataDir: e.dir, provider: e.rt, ctx: ctx}
			authority, keys, err := s.openReservationAuthority()
			if err != nil {
				t.Fatal(err)
			}
			served := control.EndpointCredentials{Username: "test", Password: "test-password"}
			route := &labops.ProxyRoute{ReservationID: hold.ID, MinimumHelperInterface: control.LabRouteTrafficInterface}
			listener, err := s.ops().ListenProxy(freeLoopbackPort(t), control.ProxyProtocolSOCKS5,
				func() (control.EndpointCredentials, error) { return served, nil }, authority, keys, func() *labops.ProxyRoute { return route })
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- listener.Serve(ctx, nil) }()
			conn, dialErr := tunnelThrough(control.ProxyProtocolSOCKS5, listener.Addr(), served, testSocksDestination)
			if conn != nil {
				_ = conn.Close()
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if (dialErr == nil) != (tt.dials > 0) || len(e.rt.streamCalls) != tt.dials {
				t.Fatalf("interface %d opened %d streams: %v", tt.level, len(e.rt.streamCalls), dialErr)
			}
		})
	}
}

// The listener's counters through ListenProxy itself: each byte a client sends counts once as upload
// and each byte it gets back once as download, across concurrent streams, with every stream counted
// as accepted and none left active once it ends.
func TestListenProxyCountsStreams(t *testing.T) {
	for _, protocol := range []string{control.ProxyProtocolSOCKS5, control.ProxyProtocolHTTPConnect} {
		t.Run(protocol, func(t *testing.T) {
			e := newEndpointHarness(t)
			e.rt.stream = newEchoStream

			holds := heldReservations(t, e.harness)
			if len(holds) != 1 {
				t.Fatalf("%d holds", len(holds))
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			s := &session{d: e.deps(), dataDir: e.dir, provider: e.rt, ctx: ctx}

			authority, keys, err := s.openReservationAuthority()
			if err != nil {
				t.Fatal(err)
			}

			route := &labops.ProxyRoute{ReservationID: holds[0].ID, IdentIPv4: holds[0].IdentIPv4, DNS: socks5.NewDNSCache()}
			served := control.EndpointCredentials{Username: "counting", Password: "counting-password"}

			listener, err := s.ops().ListenProxy(freeLoopbackPort(t), protocol,
				func() (control.EndpointCredentials, error) { return served, nil }, authority, keys,
				func() *labops.ProxyRoute { return route })
			if err != nil {
				t.Fatal(err)
			}

			serving := make(chan error, 1)
			go func() { serving <- listener.Serve(ctx, nil) }()

			// Below, at and above one 32 KiB relay buffer.
			sizes := []int{1, 32 * 1024, 300_000}
			var wg sync.WaitGroup
			errs := make(chan error, len(sizes))

			for i, size := range sizes {
				wg.Add(1)

				go func() {
					defer wg.Done()

					c, err := tunnelThrough(protocol, listener.Addr(), served, testSocksDestination)
					if err != nil {
						errs <- err
						return
					}
					defer c.Close()

					sent := bytes.Repeat([]byte{byte(i), 0, 0xff}, size/3+1)[:size]

					go func() {
						_, _ = c.Write(sent)
						_ = c.(*net.TCPConn).CloseWrite()
					}()

					echoed, err := io.ReadAll(c)
					if err != nil || !bytes.Equal(echoed, twice(sent)) {
						errs <- fmt.Errorf("stream of %d bytes: %d echoed, %v", size, len(echoed), err)
					}
				}()
			}

			wg.Wait()
			close(errs)

			for err := range errs {
				t.Error(err)
			}

			total := int64(0)
			for _, size := range sizes {
				total += int64(size)
			}

			want := labops.ProxyMetricsView{Accepted: int64(len(sizes)), BytesSent: total, BytesReceived: 2 * total}

			var got labops.ProxyMetricsView
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if got = listener.Metrics(); got == want {
					break
				}
			}

			if got != want {
				t.Fatalf("metrics %+v, want %+v", got, want)
			}

			cancel()

			if err := <-serving; err != nil {
				t.Fatal(err)
			}

			if len(e.rt.streamCalls) != len(sizes) {
				t.Fatalf("%d streams opened", len(e.rt.streamCalls))
			}
		})
	}
}
