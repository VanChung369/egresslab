// Package socks5 serves SOCKS5 CONNECT (RFC 1928, 1929) and HTTP CONNECT. It never dials and never
// asks the host's resolver: every connection, DNS queries included, goes through DialFunc, which the
// trusted runtime transport provides.
package socks5

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// handshakeTimeout bounds the handshake, a name's resolution and the reply after the dial. The dial
// itself is bounded by the transport.
var handshakeTimeout = time.Minute

// authenticationTimeout bounds everything before the request is read: a silent client must not keep
// its proxy slot for handshakeTimeout.
var authenticationTimeout = 5 * time.Second

// uploadIdleAfterFin bounds a client that keeps its side open after the destination finished.
var uploadIdleAfterFin = 30 * time.Second

// downloadIdleAfterFin bounds a destination that sends nothing after the client finished: until it
// closes, the stream holds one of the runtime's stream slots. A destination that keeps sending is
// never cut, and nothing applies while both sides are open.
var downloadIdleAfterFin = time.Minute

// Reply codes (RFC 1928, section 6).
const (
	replySucceeded           = 0
	replyGeneralFailure      = 1
	replyNotAllowed          = 2
	replyCommandNotSupported = 7
	replyAddressNotSupported = 8
)

// ErrNotAllowed: DialFunc refuses the destination by policy.
var ErrNotAllowed = errors.New("destination not allowed")

type Stream interface {
	io.ReadWriteCloser
	CloseWrite() error
	BoundAddr() netip.AddrPort
}

type DialFunc func(context.Context, netip.AddrPort) (Stream, error)

// ServeConn closes client. Domain names, IPv6, BIND and UDP ASSOCIATE are refused.
func ServeConn(ctx context.Context, client *net.TCPConn, username, password string, dial DialFunc) error {
	return ServeConnWithResolver(ctx, client, username, password, dial, nil)
}

// ServeConnWithResolver: a resolved address goes through dial like any IPv4 destination, and a name
// that is an IPv4 address is dialed without a lookup. Without resolve, domain names are refused.
func ServeConnWithResolver(ctx context.Context, client *net.TCPConn, username, password string, dial DialFunc,
	resolve ResolveFunc) error {
	return serveSOCKS5(ctx, client, username, password, dial, resolve, false)
}

func ServeLocalConnWithoutAuthentication(ctx context.Context, client *net.TCPConn, dial DialFunc, resolve ResolveFunc) error {
	if !loopbackClient(client) {
		_ = client.Close()
		return ErrNotAllowed
	}
	return serveSOCKS5(ctx, client, "", "", dial, resolve, true)
}

func loopbackClient(client *net.TCPConn) bool {
	return client.LocalAddr().(*net.TCPAddr).IP.IsLoopback() && client.RemoteAddr().(*net.TCPAddr).IP.IsLoopback()
}

func serveSOCKS5(ctx context.Context, client *net.TCPConn, username, password string, dial DialFunc,
	resolve ResolveFunc, noAuthentication bool) (err error) {
	// The callback stays registered through closeClient's drain, so a cancel ends that too.
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer func() {
		closeClient(client, err)
		stop()
	}()

	started := time.Now()
	_ = client.SetDeadline(started.Add(min(authenticationTimeout, handshakeTimeout)))

	if err := authenticate(client, username, password, noAuthentication); err != nil {
		return err
	}

	var header [4]byte
	if _, err := io.ReadFull(client, header[:]); err != nil {
		return err
	}

	if header[0] != 5 || header[2] != 0 {
		return errors.New("invalid SOCKS5 request")
	}

	if header[1] != 1 {
		_ = reply(client, replyCommandNotSupported, netip.AddrPort{})
		return errors.New("unsupported SOCKS5 command")
	}

	var ip netip.Addr
	var domain string
	var nameless bool

	switch header[3] {
	case 1: // IPv4
		var raw [4]byte
		if _, err := io.ReadFull(client, raw[:]); err != nil {
			return err
		}

		ip = netip.AddrFrom4(raw)

	case 3: // domain name
		if resolve == nil {
			_ = reply(client, replyAddressNotSupported, netip.AddrPort{})
			return errors.New("domain resolution unavailable")
		}

		var length [1]byte
		if _, err := io.ReadFull(client, length[:]); err != nil {
			return err
		}

		raw := make([]byte, int(length[0]))
		if _, err := io.ReadFull(client, raw); err != nil {
			return err
		}

		domain = string(raw)

		// Refused below, once the whole request, port included, has been read.
		nameless = domain == ""

	default:
		_ = reply(client, replyAddressNotSupported, netip.AddrPort{})
		return errors.New("only IPv4 destinations and domain names are supported")
	}

	var portBytes [2]byte
	if _, err := io.ReadFull(client, portBytes[:]); err != nil {
		return err
	}

	port := binary.BigEndian.Uint16(portBytes[:])
	_ = client.SetDeadline(started.Add(handshakeTimeout))

	if nameless {
		_ = reply(client, replyGeneralFailure, netip.AddrPort{})
		return errors.New("empty domain")
	}

	// Refused before anything is resolved.
	if refusedPort(port) {
		_ = reply(client, replyNotAllowed, netip.AddrPort{})
		return ErrNotAllowed
	}

	if literal, err := netip.ParseAddr(domain); err == nil {
		if !literal.Is4() {
			_ = reply(client, replyAddressNotSupported, netip.AddrPort{})
			return errors.New("only IPv4 destinations and domain names are supported")
		}

		ip, domain = literal, ""
	}

	if domain != "" {
		resolved, err := resolveDomain(ctx, client, resolve, domain)
		if err != nil {
			code := byte(replyGeneralFailure)
			if errors.Is(err, ErrNotAllowed) {
				code = replyNotAllowed
			}

			_ = reply(client, code, netip.AddrPort{})

			return err
		}

		ip = resolved
	}

	destination := netip.AddrPortFrom(ip, port)

	target, err := dial(ctx, destination)
	replyAfterDial(client)

	if err != nil {
		code := byte(replyGeneralFailure)
		if errors.Is(err, ErrNotAllowed) {
			code = replyNotAllowed
		}

		_ = reply(client, code, netip.AddrPort{})

		return err
	}
	defer target.Close()

	if err := reply(client, replySucceeded, target.BoundAddr()); err != nil {
		return err
	}

	relay(client, target, nil)

	return nil
}

var refuseLinger = time.Second

const refuseDrainLimit = 64 << 10

// closeClient closes a client; after a refusal (err set), without a reset. A socket closed with
// unread input sends RST (Windows always does), and the client may then lose the refusal it has not
// read yet. So a refused client first gets a FIN, and what it still sends is dropped until it
// closes, for at most refuseLinger and refuseDrainLimit bytes; past those, a reset is still possible.
func closeClient(client *net.TCPConn, err error) {
	if err != nil {
		_ = client.CloseWrite()
		_ = client.SetReadDeadline(time.Now().Add(refuseLinger))
		_, _ = io.CopyN(io.Discard, client, refuseDrainLimit)
	}

	_ = client.Close()
}

// refusedPort: no CONNECT reaches port 0 or a DNS port, whatever the destination.
func refusedPort(port uint16) bool {
	return port == 0 || port == 53 || port == 853
}

// resolveDomain starts client's handshake budget over, so that even a failure still gets its reply
// out, and the dial then keeps the budget it had without a name.
func resolveDomain(ctx context.Context, client net.Conn, resolve ResolveFunc, domain string) (netip.Addr, error) {
	_ = client.SetDeadline(time.Now().Add(handshakeTimeout))

	resolved, err := resolve(ctx, domain)
	if err == nil && !resolved.Is4() {
		err = errDNSNoAnswer
	}

	if err != nil {
		return netip.Addr{}, fmt.Errorf("isolated DNS resolution failed: %w", err)
	}

	_ = client.SetDeadline(time.Now().Add(handshakeTimeout))

	return resolved, nil
}

// replyAfterDial gives the reply a budget of its own: a slow dial must not leave a success unsent
// while the stream is already open.
func replyAfterDial(client net.Conn) {
	_ = client.SetDeadline(time.Now().Add(handshakeTimeout))
}

// closeTraceOutput receives the relay events that EGRESSLAB_TRACE_CLOSE=1 turns on: the client's
// port and timings only, no address, credential or traffic.
var closeTraceOutput io.Writer = os.Stderr

func closeTracer(client *net.TCPConn) func(string) {
	if os.Getenv("EGRESSLAB_TRACE_CLOSE") != "1" {
		return func(string) {}
	}

	out := closeTraceOutput
	started := time.Now()
	port := 0

	if addr, ok := client.RemoteAddr().(*net.TCPAddr); ok {
		port = addr.Port
	}

	return func(event string) {
		_, _ = fmt.Fprintf(out, "close_trace pid=%d port=%d at=%s elapsed=%s event=%s\n", os.Getpid(), port,
			time.Now().UTC().Format(time.RFC3339Nano), time.Since(started), event)
	}
}

// relay sends early (what the client sent before its CONNECT was answered) first. Each side's finish
// is forwarded, and a half-closed relay is bounded by uploadIdleAfterFin and downloadIdleAfterFin.
// The caller closes target.
func relay(client *net.TCPConn, target Stream, early []byte) {
	_ = client.SetDeadline(time.Time{})

	trace := closeTracer(client)
	trace("relay-start")
	defer trace("relay-return")

	finished := make(chan struct{})
	defer close(finished)

	// A stream that ended in the runtime ends the client at once.
	if ender, ok := target.(interface{ Done() <-chan struct{} }); ok {
		go func() {
			select {
			case <-ender.Done():
				// Also this side's own Close, so not proof that the runtime ended it.
				trace("target-done")
				_ = client.Close()
				_ = target.Close()
			case <-finished:
			}
		}()
	}

	var downloaded atomic.Bool

	// Monotonic: a wall-clock step neither cuts a sending destination nor extends a silent one.
	relayStart := time.Now()
	elapsed := func() time.Duration { return time.Since(relayStart) }

	// The last byte from the destination, or the client's finish if later.
	var lastDownload atomic.Int64

	// Armed once, at the client's finish; it rearms itself while the destination still sends.
	var (
		idle        *time.Timer
		idleMu      sync.Mutex
		idleStopped bool
	)

	idleCheck := func() {
		quiet := elapsed() - time.Duration(lastDownload.Load())
		if quiet >= downloadIdleAfterFin {
			trace("download-idle-timeout")
			trace("target-close-start")
			_ = target.Close()
			trace("target-close-return")
			_ = client.Close()

			return
		}

		idleMu.Lock()
		if !idleStopped {
			idle.Reset(downloadIdleAfterFin - quiet)
		}
		idleMu.Unlock()
	}

	defer func() {
		idleMu.Lock()
		idleStopped = true
		if idle != nil {
			idle.Stop()
		}
		idleMu.Unlock()
	}()

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()

		if len(early) > 0 {
			if _, err := target.Write(early); err != nil {
				_ = target.Close()
				_ = client.Close()

				return
			}
		}

		buf := make([]byte, 32*1024)

		for {
			if downloaded.Load() {
				_ = client.SetReadDeadline(time.Now().Add(uploadIdleAfterFin))
			}

			n, err := client.Read(buf)
			if n > 0 {
				if _, werr := target.Write(buf[:n]); werr != nil {
					_ = target.Close()
					_ = client.Close()

					return
				}
			}

			if errors.Is(err, io.EOF) {
				trace("client-fin")

				// Armed before the FIN: forwarding it can block behind a full upload pipe.
				if !downloaded.Load() {
					lastDownload.Store(int64(elapsed()))

					armed := false

					idleMu.Lock()
					if !idleStopped {
						idle = time.AfterFunc(downloadIdleAfterFin, idleCheck)
						armed = true
					}
					idleMu.Unlock()

					// Outside idleMu: a blocked trace must not hold the timer's cleanup.
					if armed {
						trace("download-idle-timer-armed")
					}
				}

				trace("target-closewrite-start")

				if err := target.CloseWrite(); err != nil {
					trace("target-closewrite-error")
				} else {
					trace("target-closewrite-return")
				}

				return
			}

			if err != nil {
				_ = target.Close()
				_ = client.Close()

				return
			}
		}
	}()

	go func() {
		defer wg.Done()

		buf := make([]byte, 32*1024)

		for {
			n, err := target.Read(buf)
			if n > 0 {
				lastDownload.Store(int64(elapsed()))

				if _, werr := client.Write(buf[:n]); werr != nil {
					_ = target.Close()
					_ = client.Close()

					return
				}
			}

			if errors.Is(err, io.EOF) {
				// EOF also comes from a closed pipe or a bad frame; only the FIN frame says the
				// destination finished.
				if fin, ok := target.(interface{ ReadEndedByFin() bool }); ok && fin.ReadEndedByFin() {
					trace("target-fin-frame")
				}

				trace("target-read-eof")
				break
			}

			if err != nil {
				_ = target.Close()
				_ = client.Close()

				return
			}
		}

		_ = client.CloseWrite()
		trace("client-closewrite-return")

		// The upload may go on, but no longer idle forever.
		downloaded.Store(true)
		_ = client.SetReadDeadline(time.Now().Add(uploadIdleAfterFin))
	}()

	wg.Wait()
}

func authenticate(conn net.Conn, username, password string, noAuthentication bool) error {
	var greeting [2]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil {
		return err
	}

	if greeting[0] != 5 || greeting[1] == 0 {
		return errors.New("invalid SOCKS5 greeting")
	}

	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return err
	}

	method := byte(2)
	if noAuthentication {
		method = 0
	}
	supported := false

	for _, offered := range methods {
		if offered == method {
			supported = true
		}
	}

	if !supported {
		_, _ = conn.Write([]byte{5, 255})
		return errors.New("the client did not offer the required SOCKS5 authentication method")
	}

	if _, err := conn.Write([]byte{5, method}); err != nil {
		return err
	}
	if noAuthentication {
		return nil
	}

	var authHeader [2]byte
	if _, err := io.ReadFull(conn, authHeader[:]); err != nil {
		return err
	}

	if authHeader[0] != 1 || authHeader[1] == 0 {
		return errors.New("invalid SOCKS5 authentication")
	}

	user := make([]byte, int(authHeader[1]))
	if _, err := io.ReadFull(conn, user); err != nil {
		return err
	}

	var length [1]byte
	if _, err := io.ReadFull(conn, length[:]); err != nil {
		return err
	}

	pass := make([]byte, int(length[0]))
	defer clear(pass)

	if _, err := io.ReadFull(conn, pass); err != nil {
		return err
	}

	validUser := subtle.ConstantTimeCompare(user, []byte(username))
	validPass := subtle.ConstantTimeCompare(pass, []byte(password))

	if validUser&validPass != 1 || username == "" || password == "" {
		_, _ = conn.Write([]byte{1, 1})
		return errors.New("SOCKS5 authentication denied")
	}

	_, err := conn.Write([]byte{1, 0})

	return err
}

func reply(conn net.Conn, code byte, bound netip.AddrPort) error {
	response := []byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0}

	if code == replySucceeded && bound.Addr().Is4() {
		ip := bound.Addr().As4()
		copy(response[4:8], ip[:])
		binary.BigEndian.PutUint16(response[8:], bound.Port())
	}

	_, err := conn.Write(response)

	return err
}
