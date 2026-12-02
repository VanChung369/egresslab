package main

// Run alone, outside any module (Go 1.25 or later):
//
//	go test scripts/soak/controlled-origin/main.go scripts/soak/controlled-origin/main_test.go

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testToken = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	testID    = "0123456789abcdef0123456789abcdef"
)

func setup(t *testing.T) *bytes.Buffer {
	t.Helper()

	output, request, delay, hold, endRead := recordOutput, requestFor, delayFor, holdFor, endReadFor
	buf := &bytes.Buffer{}

	recordOutput, requestFor, delayFor, holdFor, endReadFor = buf, 2*time.Second, 150*time.Millisecond,
		100*time.Millisecond, 2*time.Second
	budget.Store(0)

	t.Cleanup(func() {
		recordOutput, requestFor, delayFor, holdFor, endReadFor = output, request, delay, hold, endRead
		budget.Store(0)
	})

	return buf
}

func request(path string, headers ...string) string {
	return "GET " + path + " HTTP/1.1\r\nHost: origin.test\r\n" + strings.Join(headers, "") + "\r\n"
}

func valid(path string) string {
	return request(path, "X-EgressLab-Benchmark-Token: "+testToken+"\r\n", "X-EgressLab-Benchmark-ID: "+testID+"\r\n")
}

// serverTLS is a throwaway certificate for 127.0.0.1, and a client config that trusts it.
func serverTLS(t *testing.T) (*tls.Config, *tls.Config) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(cert)

	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
			MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}},
		&tls.Config{RootCAs: roots, ServerName: "127.0.0.1", NextProtos: []string{"http/1.1"}}
}

type session struct {
	resp     *http.Response
	body     []byte
	released int
	after    error // what the client read after the body, if it read on
}

// exchange serves one loopback connection with o: over TLS when server is set, else plain TCP. after
// runs once the response has been read, before the client closes; it may read on.
func exchange(t *testing.T, o *origin, server, client *tls.Config, raw string,
	after func(conn net.Conn, tcp *net.TCPConn) error) session {
	t.Helper()

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var released atomic.Int32
	done := make(chan struct{})

	go func() {
		defer close(done)

		c, err := ln.Accept()
		if err != nil {
			return
		}

		release := func() { released.Add(1) }

		if server == nil {
			o.serve(c, nil, release)
			return
		}

		rc := &countingConn{Conn: c}
		o.serve(tls.Server(rc, server), rc, release)
	}()

	tcp, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()

	_ = tcp.SetDeadline(time.Now().Add(10 * time.Second))

	var conn net.Conn = tcp
	if client != nil {
		conn = tls.Client(tcp, client)
	}

	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}

	var s session

	if resp, err := http.ReadResponse(bufio.NewReader(conn), nil); err == nil {
		if s.body, err = io.ReadAll(resp.Body); err != nil {
			t.Fatal(err)
		}

		s.resp = resp
	}

	if after != nil {
		s.after = after(conn, tcp.(*net.TCPConn))
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return")
	}

	s.released = int(released.Load())

	return s
}

type event struct {
	RequestID string `json:"request_id"`
	Mode      string `json:"mode"`
	Event     string `json:"event"`
	PeerTag   string `json:"peer_tag"`
	At        string `json:"at"`
}

func events(t *testing.T, buf *bytes.Buffer) []event {
	t.Helper()

	var out []event

	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}

		var e event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("bad event line %q: %v", line, err)
		}

		out = append(out, e)
	}

	return out
}

func names(list []event) []string {
	var out []string
	for _, e := range list {
		out = append(out, e.Event)
	}

	return out
}

func at(t *testing.T, list []event, name string) time.Time {
	t.Helper()

	for _, e := range list {
		if e.Event == name {
			when, err := time.Parse(time.RFC3339Nano, e.At)
			if err != nil {
				t.Fatal(err)
			}

			return when
		}
	}

	t.Fatalf("no %s event", name)

	return time.Time{}
}

func newOrigin() *origin {
	return &origin{token: testToken, slots: make(chan struct{}, maxConnections)}
}

func TestParseRoute(t *testing.T) {
	for path, want := range map[string]bool{
		"/close/65536": true, "/hold/262144": true, "/delay/65536": true,
		"/close/65535": false, "/close/131072": false, "/stream/65536": false, "/close": false,
		"/close/65536/": false, "close/65536": false, "/close/65536?x=1": false, "//close/65536": false,
		"/CLOSE/65536": false, "/close/+65536": false, "": false,
	} {
		mode, size, ok := parseRoute(path)
		if ok != want || (ok && (mode == "" || size == 0)) {
			t.Errorf("%q: %q %d %t", path, mode, size, ok)
		}
	}
}

// The same vector is in test_dual_tunnel_load.py.
func TestPeerFingerprintVector(t *testing.T) {
	if got := peerFingerprint(testToken, "203.0.113.7"); got != "b3378fbbbc358caa9763f534a333c7a579f7d2f9b5fb03e8c6593308b16c6d5c" {
		t.Fatal(got)
	}

	if peerFingerprint(testToken, "203.0.113.8") == peerFingerprint(testToken, "203.0.113.7") {
		t.Fatal("two addresses share a tag")
	}
}

func TestReserveBudget(t *testing.T) {
	setup(t)

	for i := 0; i < maxBudget/262144; i++ {
		if !reserveBudget(262144) {
			t.Fatalf("refused at %d", i)
		}
	}

	if reserveBudget(65536) || budget.Load() != maxBudget {
		t.Fatalf("over the budget: %d", budget.Load())
	}

	budget.Store(0)

	var wg sync.WaitGroup
	for range 8192 {
		wg.Go(func() { reserveBudget(65536) })
	}
	wg.Wait()

	if budget.Load() != maxBudget {
		t.Fatalf("concurrent reservations: %d", budget.Load())
	}
}

func closeWrite(_ net.Conn, tcp *net.TCPConn) error { return tcp.CloseWrite() }

func TestServeModes(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		after      func(net.Conn, *net.TCPConn) error
		want       []string
	}{
		{"close", "/close/65536", nil, []string{"accepted", "body-sent", "close-start", "close-return"}},
		{"delay", "/delay/262144", closeWrite,
			[]string{"accepted", "body-sent", "client-eof", "close-start", "close-return"}},
		{"hold", "/hold/65536", closeWrite,
			[]string{"accepted", "body-sent", "client-eof", "hold-start", "hold-end", "close-start", "close-return"}},
		{"hold, extra data", "/hold/65536", func(c net.Conn, _ *net.TCPConn) error { _, err := c.Write([]byte("x")); return err },
			[]string{"accepted", "body-sent", "client-extra-data", "hold-start", "hold-end", "close-start", "close-return"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := setup(t)

			s := exchange(t, newOrigin(), nil, nil, valid(tc.path), tc.after)
			if s.resp == nil || s.resp.StatusCode != 200 || s.resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("response: %+v", s.resp)
			}

			size := int(s.resp.ContentLength)
			if !bytes.Equal(s.body, payloads[size]) || s.released != 1 {
				t.Fatalf("body of %d bytes, released %d", len(s.body), s.released)
			}

			// ReadResponse moves "Connection: close" into Close.
			if (tc.name == "close") != s.resp.Close || (tc.name != "close" && s.resp.Header.Get("Connection") != "keep-alive") {
				t.Fatalf("connection header: close %t, %q", s.resp.Close, s.resp.Header.Get("Connection"))
			}

			list := events(t, buf)
			if got := names(list); !slices.Equal(got, tc.want) {
				t.Fatalf("events %v, want %v", got, tc.want)
			}

			tag := peerFingerprint(testToken, "127.0.0.1")
			for _, e := range list {
				if e.RequestID != testID || e.PeerTag != tag || !strings.HasPrefix(tc.path, "/"+e.Mode+"/") {
					t.Fatalf("event %+v", e)
				}
			}

			switch {
			case strings.HasPrefix(tc.path, "/delay"):
				if gap := at(t, list, "close-start").Sub(at(t, list, "body-sent")); gap < delayFor {
					t.Fatalf("closed %v after the body", gap)
				}
			case strings.HasPrefix(tc.path, "/hold"):
				if gap := at(t, list, "hold-end").Sub(at(t, list, "hold-start")); gap < holdFor {
					t.Fatalf("held %v", gap)
				}
			}

			if budget.Load() != int64(size) {
				t.Fatalf("budget %d", budget.Load())
			}
		})
	}
}

// Over TLS: a close_notify and a bare FIN read alike through tls.Conn, and are told apart by the raw
// bytes; a delayed close after a close_notify is a clean close, not a reset.
func TestServeClientEndsOverTLS(t *testing.T) {
	server, client := serverTLS(t)

	readToEnd := func(c net.Conn) error {
		_, err := io.ReadAll(c)
		return err
	}

	for _, tc := range []struct {
		name, path string
		after      func(net.Conn, *net.TCPConn) error
		end        string
	}{
		{"hold, close_notify", "/hold/65536", func(c net.Conn, _ *net.TCPConn) error {
			return c.(*tls.Conn).CloseWrite()
		}, "client-close-notify"},
		{"hold, bare FIN", "/hold/65536", closeWrite, "client-fin"},
		{"delay, close_notify", "/delay/65536", func(c net.Conn, _ *net.TCPConn) error {
			if err := c.(*tls.Conn).CloseWrite(); err != nil {
				return err
			}

			return readToEnd(c)
		}, "client-close-notify"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := setup(t)

			s := exchange(t, newOrigin(), server, client, valid(tc.path), tc.after)
			if s.resp == nil || s.resp.StatusCode != 200 || len(s.body) != 65536 {
				t.Fatalf("response: %+v", s.resp)
			}

			if s.after != nil {
				t.Fatalf("after the body: %v", s.after)
			}

			if list := names(events(t, buf)); !slices.Contains(list, tc.end) {
				t.Fatalf("events %v, want %s", list, tc.end)
			}
		})
	}
}

func TestServeClientEndTimeout(t *testing.T) {
	buf := setup(t)
	endReadFor = 100 * time.Millisecond

	exchange(t, newOrigin(), nil, nil, valid("/hold/65536"), nil)

	if list := names(events(t, buf)); !slices.Contains(list, "client-end-timeout") {
		t.Fatalf("events %v", list)
	}
}

func TestServeRefusals(t *testing.T) {
	token := "X-EgressLab-Benchmark-Token: " + testToken + "\r\n"
	id := "X-EgressLab-Benchmark-ID: " + testID + "\r\n"

	for name, raw := range map[string]string{
		"wrong token":   request("/close/65536", "X-EgressLab-Benchmark-Token: "+strings.Repeat("0", 64)+"\r\n", id),
		"no token":      request("/close/65536", id),
		"two tokens":    request("/close/65536", token, token, id),
		"no ID":         request("/close/65536", token),
		"two IDs":       request("/close/65536", token, id, id),
		"short ID":      request("/close/65536", token, "X-EgressLab-Benchmark-ID: 0123\r\n"),
		"upper-case ID": request("/close/65536", token, "X-EgressLab-Benchmark-ID: "+strings.ToUpper(testID)+"\r\n"),
		"bad route":     valid("/stream/65536"),
		"bad size":      valid("/close/1048576"),
		"query":         valid("/close/65536?x=1"),
		"POST":          strings.Replace(valid("/close/65536"), "GET", "POST", 1),
		"HTTP/1.0":      strings.Replace(valid("/close/65536"), "HTTP/1.1", "HTTP/1.0", 1),
		"a body":        request("/close/65536", token, id, "Content-Length: 1\r\n") + "x",
		"chunked":       request("/close/65536", token, id, "Transfer-Encoding: chunked\r\n") + "0\r\n\r\n",
		"not HTTP":      "hello\r\n\r\n",
		"too long":      request("/close/65536", token, id, "X-Pad: "+strings.Repeat("a", 9000)+"\r\n"),
	} {
		t.Run(name, func(t *testing.T) {
			buf := setup(t)

			s := exchange(t, newOrigin(), nil, nil, raw, nil)
			if s.resp != nil || s.released != 1 {
				t.Fatalf("answered %v, released %d", s.resp, s.released)
			}

			if buf.Len() != 0 || budget.Load() != 0 {
				t.Fatalf("recorded %q, budget %d", buf.String(), budget.Load())
			}
		})
	}
}

// An unfinished request leaves the pending pool only at its deadline.
func TestServeRequestDeadline(t *testing.T) {
	buf := setup(t)
	requestFor = 100 * time.Millisecond

	s := exchange(t, newOrigin(), nil, nil, "GET /close/65536 HTTP/1.1\r\n", nil)
	if s.resp != nil || s.released != 1 || buf.Len() != 0 {
		t.Fatalf("answered %v, released %d, recorded %q", s.resp, s.released, buf.String())
	}
}

// Authenticated refusals are logged with the request and the peer's tag, and charge nothing.
func TestServeAuthenticatedRefusals(t *testing.T) {
	t.Run("capacity", func(t *testing.T) {
		buf := setup(t)
		o := newOrigin()

		for range maxConnections {
			o.slots <- struct{}{}
		}

		if s := exchange(t, o, nil, nil, valid("/close/65536"), nil); s.resp != nil || s.released != 1 {
			t.Fatalf("answered %v, released %d", s.resp, s.released)
		}

		if list := events(t, buf); len(list) != 1 || list[0].Event != "refused-capacity" || list[0].RequestID != testID ||
			list[0].PeerTag != peerFingerprint(testToken, "127.0.0.1") || budget.Load() != 0 {
			t.Fatalf("events %+v, budget %d", list, budget.Load())
		}
	})

	t.Run("budget", func(t *testing.T) {
		buf := setup(t)
		budget.Store(maxBudget - 65535)
		o := newOrigin()

		if s := exchange(t, o, nil, nil, valid("/close/65536"), nil); s.resp != nil {
			t.Fatalf("answered past the budget: %d", s.resp.StatusCode)
		}

		if list := events(t, buf); len(list) != 1 || list[0].Event != "refused-budget" ||
			budget.Load() != maxBudget-65535 || len(o.slots) != 0 {
			t.Fatalf("events %+v, budget %d, slots %d", list, budget.Load(), len(o.slots))
		}
	})
}

func TestServeGivesItsSlotBack(t *testing.T) {
	setup(t)
	o := newOrigin()

	exchange(t, o, nil, nil, valid("/close/65536"), nil)

	if len(o.slots) != 0 {
		t.Fatalf("slots held: %d", len(o.slots))
	}
}
