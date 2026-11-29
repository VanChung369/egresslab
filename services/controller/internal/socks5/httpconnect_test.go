package socks5

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func basicAuth(user, pass string) string {
	return "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)) + "\r\n"
}

func connectHead(authority string, headers ...string) string {
	return "CONNECT " + authority + " HTTP/1.1\r\nHost: " + authority + "\r\n" + strings.Join(headers, "") + "\r\n"
}

// readHead reads one response head byte by byte, so that nothing after it is consumed.
func readHead(t *testing.T, c net.Conn) string {
	t.Helper()

	var head []byte

	one := make([]byte, 1)
	for !strings.HasSuffix(string(head), "\r\n\r\n") {
		if _, err := io.ReadFull(c, one); err != nil {
			t.Fatalf("response head %q: %v", head, err)
		}

		head = append(head, one[0])
	}

	return string(head)
}

// The bytes a client sends right behind its request reach the destination first.
func TestHTTPConnectRelaysEarlyData(t *testing.T) {
	h := &harness{echo: echoServer(t), httpConnect: true}
	c := serve(t, h)

	if _, err := io.WriteString(c, connectHead("93.184.216.34:443", basicAuth(testUser, testPass))+"early"); err != nil {
		t.Fatal(err)
	}

	if head := readHead(t, c); head != "HTTP/1.1 200 Connection established\r\n\r\n" {
		t.Fatalf("unexpected answer %q", head)
	}

	expect(t, c, []byte("early"))

	if target, _ := h.target.Load().(netip.AddrPort); target.String() != "93.184.216.34:443" {
		t.Fatalf("dialed %v", target)
	}

	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}

	expect(t, c, []byte("hello"))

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

func TestHTTPConnectByDomainName(t *testing.T) {
	var asked atomic.Value

	h := &harness{echo: echoServer(t), httpConnect: true, resolve: func(_ context.Context, name string) (netip.Addr, error) {
		asked.Store(name)
		return netip.MustParseAddr("93.184.216.34"), nil
	}}
	c := serve(t, h)

	if _, err := io.WriteString(c, connectHead("example.com:8443", basicAuth(testUser, testPass))); err != nil {
		t.Fatal(err)
	}

	if head := readHead(t, c); !strings.HasPrefix(head, "HTTP/1.1 200 ") {
		t.Fatalf("unexpected answer %q", head)
	}

	if name, _ := asked.Load().(string); name != "example.com" {
		t.Fatalf("resolved %q", name)
	}

	if target, _ := h.target.Load().(netip.AddrPort); target.String() != "93.184.216.34:8443" || h.dialed.Load() != 1 {
		t.Fatalf("dialed %v", target)
	}

	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadAll(c); err != nil {
		t.Fatal(err)
	}

	if err := <-h.done; err != nil {
		t.Fatal(err)
	}
}

func TestHTTPConnectRefusals(t *testing.T) {
	auth := basicAuth(testUser, testPass)

	for name, tt := range map[string]struct {
		request    string
		resolveErr error
		dialErr    error
		status     int
		resolves   bool
		dials      bool
	}{
		"no credentials":    {request: connectHead("93.184.216.34:443"), status: 407},
		"wrong password":    {request: connectHead("93.184.216.34:443", basicAuth(testUser, "wrong")), status: 407},
		"wrong user":        {request: connectHead("93.184.216.34:443", basicAuth("other", testPass)), status: 407},
		"two credentials":   {request: connectHead("93.184.216.34:443", auth, auth), status: 407},
		"another scheme":    {request: connectHead("93.184.216.34:443", "Proxy-Authorization: Bearer abc\r\n"), status: 407},
		"no colon":          {request: connectHead("93.184.216.34:443", "Proxy-Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte(testUser+testPass))+"\r\n"), status: 407},
		"forwarding":        {request: "GET http://example.com/ HTTP/1.1\r\nHost: example.com\r\n" + auth + "\r\n", status: 405},
		"DNS port":          {request: connectHead("example.com:53", auth), status: 403},
		"DNS over TLS port": {request: connectHead("93.184.216.34:853", auth), status: 403},
		"port zero":         {request: connectHead("example.com:0", auth), status: 403},
		"IPv6 literal":      {request: connectHead("[2001:db8::1]:443", auth), status: 403},
		"no port":           {request: connectHead("example.com", auth), status: 400},
		"padded port":       {request: connectHead("example.com:0443", auth), status: 400},
		"port out of range": {request: connectHead("example.com:65536", auth), status: 400},
		"path":              {request: connectHead("/index.html", auth), status: 400},
		"content":           {request: connectHead("93.184.216.34:443", auth, "Content-Length: 5\r\n") + "hello", status: 400},
		"chunked":           {request: connectHead("93.184.216.34:443", auth, "Transfer-Encoding: chunked\r\n") + "0\r\n\r\n", status: 400},
		"oversized head":    {request: connectHead("93.184.216.34:443", auth, "X-Pad: "+strings.Repeat("a", maxHTTPConnectHead)+"\r\n"), status: 400},
		"garbage":           {request: "\x05\x01\x02\r\n\r\n", status: 400},
		"path with a port":  {request: connectHead("/index.html:80", auth), status: 400},
		"bracketed IPv4":    {request: connectHead("[93.184.216.34]:443", auth), status: 400},
		"name with a slash": {request: connectHead("example.com/x:443", auth), status: 400},
		// Spellings net/http reads leniently are refused outright.
		"space before the colon": {request: connectHead("93.184.216.34:443", auth, "Proxy-Authorization : Basic eA==\r\n"), status: 400},
		"folded field":           {request: connectHead("93.184.216.34:443", auth, "X-Folded: a\r\n b\r\n"), status: 400},
		"bare CR":                {request: connectHead("93.184.216.34:443", auth, "X-CR: a\rb\r\n"), status: 400},
		"DEL in a field":         {request: connectHead("93.184.216.34:443", auth, "X-Del: a\x7fb\r\n"), status: 400},
		"two Host fields":        {request: connectHead("93.184.216.34:443", auth, "Host: other.example\r\n"), status: 400},
		"no Host in HTTP/1.1":    {request: "CONNECT 93.184.216.34:443 HTTP/1.1\r\n" + auth + "\r\n", status: 400},
		"Host with a bad port":   {request: "CONNECT 93.184.216.34:443 HTTP/1.1\r\nHost: example.com:abc\r\n" + auth + "\r\n", status: 400},
		"Host with a bare colon": {request: "CONNECT 93.184.216.34:443 HTTP/1.1\r\nHost: example.com:\r\n" + auth + "\r\n", status: 400},
		// Malformed before credentials: 400, not 407.
		"no Host, no credentials": {request: "CONNECT 93.184.216.34:443 HTTP/1.1\r\n\r\n", status: 400},
		"invalid Host":            {request: "CONNECT 93.184.216.34:443 HTTP/1.1\r\nHost: a/b\r\n" + auth + "\r\n", status: 400},
		"method not a token":      {request: "CON(NECT 93.184.216.34:443 HTTP/1.1\r\nHost: a\r\n" + auth + "\r\n", status: 400},
		"HTTP/1.0 chunked": {request: "CONNECT 93.184.216.34:443 HTTP/1.0\r\n" + auth + "Transfer-Encoding: chunked\r\n\r\n",
			status: 400},
		"HTTP/2":            {request: "CONNECT 93.184.216.34:443 HTTP/2.0\r\n" + auth + "\r\n", status: 400},
		"lower-case method": {request: "connect 93.184.216.34:443 HTTP/1.1\r\nHost: a\r\n" + auth + "\r\n", status: 405},
		"extra space":       {request: "CONNECT  93.184.216.34:443 HTTP/1.1\r\n" + auth + "\r\n", status: 400},
		"resolution failed": {request: connectHead("example.com:443", auth), resolveErr: errors.New("DoH failed"), status: 502, resolves: true},
		"name refused":      {request: connectHead("printer.local:443", auth), resolveErr: ErrNotAllowed, status: 403, resolves: true},
		"dial refused":      {request: connectHead("1.1.1.1:443", auth), dialErr: ErrNotAllowed, status: 403, dials: true},
		"dial failed":       {request: connectHead("93.184.216.34:443", auth), dialErr: errors.New("unreachable"), status: 502, dials: true},
	} {
		t.Run(name, func(t *testing.T) {
			var resolved atomic.Int32

			h := &harness{echo: echoServer(t), httpConnect: true, dialErr: tt.dialErr,
				resolve: func(context.Context, string) (netip.Addr, error) {
					resolved.Add(1)
					return netip.MustParseAddr("93.184.216.34"), tt.resolveErr
				}}
			c := serve(t, h)

			// Written in the background: an oversized head is refused before it is all sent.
			go func() { _, _ = io.WriteString(c, tt.request) }()

			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()

			if resp.StatusCode != tt.status || !resp.Close {
				t.Fatalf("answered %d (close %v), want %d", resp.StatusCode, resp.Close, tt.status)
			}

			if tt.status == 407 && resp.Header.Get("Proxy-Authenticate") != `Basic realm="EgressLab"` {
				t.Fatalf("407 without a challenge: %q", resp.Header.Get("Proxy-Authenticate"))
			}

			if tt.status == 405 && resp.Header.Get("Allow") != "CONNECT" {
				t.Fatalf("405 without Allow: %q", resp.Header.Get("Allow"))
			}

			if err := <-h.done; err == nil {
				t.Fatal("refusal reported success")
			}

			if (resolved.Load() == 1) != tt.resolves || (h.dialed.Load() == 1) != tt.dials {
				t.Fatalf("resolved %d, dialed %d times", resolved.Load(), h.dialed.Load())
			}
		})
	}
}

// HTTP/1.0, LF line ends and an empty content length are accepted.
func TestHTTPConnectAcceptsHTTP10(t *testing.T) {
	h := &harness{echo: echoServer(t), httpConnect: true}
	c := serve(t, h)

	auth := strings.TrimSuffix(basicAuth(testUser, testPass), "\r\n")
	if _, err := io.WriteString(c, "CONNECT 93.184.216.34:443 HTTP/1.0\n"+auth+"\nContent-Length: 0\n\n"); err != nil {
		t.Fatal(err)
	}

	if head := readHead(t, c); !strings.HasPrefix(head, "HTTP/1.1 200 ") {
		t.Fatalf("unexpected answer %q", head)
	}

	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadAll(c); err != nil {
		t.Fatal(err)
	}

	if err := <-h.done; err != nil {
		t.Fatal(err)
	}
}

// Data right behind a head at, or just under, the head's limit arrives whole and in order: part of
// it from the head's buffer, the rest from the socket.
func TestHTTPConnectEarlyDataAtTheHeadLimit(t *testing.T) {
	payload := make([]byte, 64*1024)
	for i := range payload {
		payload[i] = byte(i * 7)
	}

	for _, size := range []int{maxHTTPConnectHead, maxHTTPConnectHead - 100, maxHTTPConnectHead - 5000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			h := &harness{echo: echoServer(t), httpConnect: true}
			c := serve(t, h)

			base := connectHead("93.184.216.34:443", basicAuth(testUser, testPass), "X-Pad: \r\n")
			head := strings.Replace(base, "X-Pad: ", "X-Pad: "+strings.Repeat("p", size-len(base)), 1)

			if len(head) != size {
				t.Fatalf("head of %d bytes", len(head))
			}

			go func() { _, _ = c.Write(append([]byte(head), payload...)) }()

			if answer := readHead(t, c); !strings.HasPrefix(answer, "HTTP/1.1 200 ") {
				t.Fatalf("unexpected answer %q", answer)
			}

			echoed := make([]byte, len(payload))
			if _, err := io.ReadFull(c, echoed); err != nil || !bytes.Equal(echoed, payload) {
				t.Fatalf("payload changed on the way: %v", err)
			}

			if err := c.CloseWrite(); err != nil {
				t.Fatal(err)
			}

			if err := <-h.done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The relay, with its half-close bounds, is the SOCKS5 server's.
func TestHTTPConnectSilentDestinationAfterClientFin(t *testing.T) {
	saved := downloadIdleAfterFin
	downloadIdleAfterFin = 300 * time.Millisecond
	t.Cleanup(func() { downloadIdleAfterFin = saved })

	dial := destinationAfterClientFin(t, 0, 0, time.Minute)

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

		done <- ServeHTTPConnect(context.Background(), c, testUser, testPass, dial, nil)
	}()

	c, err := net.DialTCP("tcp4", nil, l.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	_ = c.SetDeadline(time.Now().Add(10 * time.Second))

	if _, err := io.WriteString(c, connectHead("93.184.216.34:443", basicAuth(testUser, testPass))); err != nil {
		t.Fatal(err)
	}

	if head := readHead(t, c); !strings.HasPrefix(head, "HTTP/1.1 200 ") {
		t.Fatalf("unexpected answer %q", head)
	}

	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a silent destination held the stream after the client finished")
	}
}
