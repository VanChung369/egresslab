// Command controlled-origin is a TLS test origin whose close behaviour is fixed per request, for Step
// 46D.6B. GET /{close|hold|delay}/{65536|262144} with the benchmark token and a request ID sends that
// many bytes, then:
//
//   - close: closes at once;
//   - delay: reads the client's end, and closes 2 s after the body;
//   - hold: reads the client's end (10 s at most), then stays silent for 75 s.
//
// Reading the client's end first keeps an unread TLS close_notify from turning the close into a reset.
// Every event goes to stdout as one JSON line with the request ID and an HMAC of the peer's address
// under the token, never the address itself; redirect stdout to a file. At most 64 connections still
// in their handshake or request, and 64 served requests at once, kept apart so that unauthenticated
// connections cannot take a served request's place; 256 MiB of response bodies per start. Build it
// alone, with the standard library only (Go 1.21 or later; the tests need 1.25):
//
//	go build -o /tmp/egresslab-controlled-origin scripts/soak/controlled-origin/main.go
package main

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxConnections = 64 // served requests at once
	maxPending     = 64 // connections still in their handshake or request
	maxBudget      = 256 * 1024 * 1024
)

var (
	requestPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	tokenPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)

	payloads = map[int][]byte{65536: bytes.Repeat([]byte{0x5a}, 65536), 262144: bytes.Repeat([]byte{0x5a}, 262144)}

	outputMu sync.Mutex
	budget   atomic.Int64

	// Variables for tests.
	recordOutput io.Writer = os.Stdout
	requestFor             = 10 * time.Second
	delayFor               = 2 * time.Second
	holdFor                = 75 * time.Second
	endReadFor             = 10 * time.Second
)

func record(id, mode, event, peerTag string) {
	outputMu.Lock()
	defer outputMu.Unlock()

	_ = json.NewEncoder(recordOutput).Encode(map[string]string{
		"request_id": id,
		"mode":       mode,
		"event":      event,
		"peer_tag":   peerTag,
		"at":         time.Now().UTC().Format(time.RFC3339Nano),
	})
}

// peerFingerprint must match peer_fingerprint in dual-tunnel-load.py.
func peerFingerprint(token, address string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("egresslab-origin-peer-v1:" + address))

	return hex.EncodeToString(mac.Sum(nil))
}

func peerTag(token string, conn net.Conn) (string, bool) {
	peer, _, err := net.SplitHostPort(conn.RemoteAddr().String())
	if err != nil {
		return "", false
	}

	return peerFingerprint(token, peer), true
}

// reserveBudget charges size against the bodies allowed for this start; nothing is ever given back.
func reserveBudget(size int64) bool {
	for {
		old := budget.Load()

		if old+size > maxBudget {
			return false
		}

		if budget.CompareAndSwap(old, old+size) {
			return true
		}
	}
}

func parseRoute(path string) (string, int, bool) {
	parts := strings.Split(path, "/")

	if len(parts) != 3 || parts[0] != "" {
		return "", 0, false
	}

	mode := parts[1]

	switch mode {
	case "close", "hold", "delay":
	default:
		return "", 0, false
	}

	size, err := strconv.Atoi(parts[2])

	// Only the canonical spelling: Atoi alone would also take "+65536".
	if err != nil || (size != 65536 && size != 262144) || parts[2] != strconv.Itoa(size) {
		return "", 0, false
	}

	return mode, size, true
}

// countingConn counts the raw bytes read under TLS, which tells a close_notify (an alert record) from a
// bare FIN: both read as io.EOF through tls.Conn.
type countingConn struct {
	net.Conn
	read atomic.Int64
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))

	return n, err
}

type origin struct {
	token string
	slots chan struct{} // served requests
}

// serve answers one connection. raw is the TLS connection's raw side, nil in tests over plain TCP.
// releasePending gives the connection's pending place back once its request is read.
func (o *origin) serve(conn net.Conn, raw *countingConn, releasePending func()) {
	defer conn.Close()

	var once sync.Once
	defer once.Do(releasePending)

	_ = conn.SetDeadline(time.Now().Add(requestFor))

	req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(conn, 8192)))
	if err != nil {
		return
	}

	if req.Method != http.MethodGet || req.ContentLength != 0 || len(req.TransferEncoding) != 0 ||
		req.Proto != "HTTP/1.1" {
		return
	}

	auth := req.Header.Values("X-EgressLab-Benchmark-Token")
	ids := req.Header.Values("X-EgressLab-Benchmark-ID")

	if len(auth) != 1 || len(ids) != 1 {
		return
	}

	if subtle.ConstantTimeCompare([]byte(auth[0]), []byte(o.token)) != 1 {
		return
	}

	id := ids[0]
	if !requestPattern.MatchString(id) {
		return
	}

	mode, size, ok := parseRoute(req.RequestURI)
	if !ok {
		return
	}

	tag, ok := peerTag(o.token, conn)
	if !ok {
		return
	}

	once.Do(releasePending)

	// Authenticated refusals are logged, so the verifier never takes them for dial failures.
	select {
	case o.slots <- struct{}{}:
		defer func() { <-o.slots }()
	default:
		record(id, mode, "refused-capacity", tag)
		return
	}

	if !reserveBudget(int64(size)) {
		record(id, mode, "refused-budget", tag)
		return
	}

	record(id, mode, "accepted", tag)

	defer func() {
		record(id, mode, "close-start", tag)
		_ = conn.Close()
		record(id, mode, "close-return", tag)
	}()

	connection := "keep-alive"
	if mode == "close" {
		connection = "close"
	}

	header := "HTTP/1.1 200 OK\r\n" +
		"Content-Type: application/octet-stream\r\n" +
		"Content-Length: " + strconv.Itoa(size) + "\r\n" +
		"Cache-Control: no-store\r\n" +
		"Connection: " + connection + "\r\n\r\n"

	_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))

	if _, err := io.WriteString(conn, header); err != nil {
		record(id, mode, "header-write-error", tag)
		return
	}

	if _, err := io.Copy(conn, bytes.NewReader(payloads[size])); err != nil {
		record(id, mode, "body-write-error", tag)
		return
	}

	record(id, mode, "body-sent", tag)

	_ = conn.SetDeadline(time.Time{})

	switch mode {
	case "close":
		return

	case "delay":
		closeAt := time.Now().Add(delayFor)
		record(id, mode, clientEnd(conn, raw, closeAt), tag)
		time.Sleep(time.Until(closeAt))

	case "hold":
		record(id, mode, clientEnd(conn, raw, time.Now().Add(endReadFor)), tag)
		record(id, mode, "hold-start", tag)
		time.Sleep(holdFor)
		record(id, mode, "hold-end", tag)
	}
}

// clientEnd reads once until deadline and names how the client ended its side. close_notify versus a
// bare FIN is inferred from raw bytes arriving during this read: TLS may already have buffered the
// alert with the request, and another record may precede a FIN, so the name is a diagnostic only.
func clientEnd(conn net.Conn, raw *countingConn, deadline time.Time) string {
	var before int64
	if raw != nil {
		before = raw.read.Load()
	}

	_ = conn.SetReadDeadline(deadline)
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	var buf [1]byte
	n, err := conn.Read(buf[:])

	var netErr net.Error

	switch {
	case n > 0:
		return "client-extra-data"
	case errors.Is(err, io.EOF) && raw == nil:
		return "client-eof"
	case errors.Is(err, io.EOF) && raw.read.Load() > before:
		return "client-close-notify"
	case errors.Is(err, io.EOF):
		return "client-fin"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "client-end-timeout"
	default:
		return "client-read-error"
	}
}

func main() {
	bind := flag.String("listen", "127.0.0.1:8443", "TLS listener")
	certFile := flag.String("cert", "", "TLS certificate")
	keyFile := flag.String("key", "", "TLS private key")

	flag.Parse()

	token := os.Getenv("EGRESSLAB_BENCH_TOKEN")
	if !tokenPattern.MatchString(token) {
		log.Fatal("Expected a 64-character hex benchmark token")
	}

	cert, err := tls.LoadX509KeyPair(*certFile, *keyFile)
	if err != nil {
		log.Fatal("Cannot load TLS certificate")
	}

	config := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"http/1.1"},
	}

	listener, err := net.Listen("tcp4", *bind)
	if err != nil {
		log.Fatal("Cannot start benchmark listener")
	}

	defer listener.Close()

	o := &origin{token: token, slots: make(chan struct{}, maxConnections)}
	pending := make(chan struct{}, maxPending)

	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				log.Fatal("Listener closed")
			}

			// A passing error (descriptors used up, say) must not end every hold in progress.
			time.Sleep(100 * time.Millisecond)

			continue
		}

		select {
		case pending <- struct{}{}:
			raw := &countingConn{Conn: conn}
			go o.serve(tls.Server(raw, config), raw, func() { <-pending })

		default:
			// Logged with the peer's tag, so a run whose connections were dropped here can tell.
			if tag, ok := peerTag(token, conn); ok {
				record("", "", "refused-pending", tag)
			}

			_ = conn.Close()
		}
	}
}
