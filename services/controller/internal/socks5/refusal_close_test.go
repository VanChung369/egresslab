package socks5

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
)

// A refusal reaches a client that reads it only after the server finished, even when the client sent
// bytes the server never parsed. A socket closed with unread input sends RST, and Windows then drops
// the reply the client has not read yet. Each request goes out in one write with its unparsed rest,
// so those bytes sit unread in the server's socket when it answers.
func TestRefusalsSurviveALateRead(t *testing.T) {
	resolve := func(context.Context, string) (netip.Addr, error) { return netip.MustParseAddr("93.184.216.34"), nil }

	// What a client sends early, behind its request.
	early := []byte("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n")

	refusal := func(code byte) []byte { return []byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0} }

	for name, tt := range map[string]struct {
		request []byte
		want    []byte
	}{
		"empty domain":             {domainRequest("", 443), refusal(replyGeneralFailure)},
		"refused port, data after": {append(connectRequest(netip.MustParseAddrPort("93.184.216.34:53")), early...), refusal(replyNotAllowed)},
		"IPv6 destination":         {append([]byte{5, 1, 0, 4}, make([]byte, 18)...), refusal(replyAddressNotSupported)},
		"unsupported command":      {[]byte{5, 2, 0, 1, 93, 184, 216, 34, 1, 187}, refusal(replyCommandNotSupported)},
	} {
		t.Run(name, func(t *testing.T) {
			h := &harness{echo: echoServer(t), resolve: resolve}
			c := serve(t, h)

			login(t, c, testUser, testPass)
			expect(t, c, []byte{1, 0})

			if _, err := c.Write(tt.request); err != nil {
				t.Fatal(err)
			}

			if err := <-h.done; err == nil {
				t.Fatal("refusal reported success")
			}

			requireOnlyThen(t, c, tt.want)
		})
	}

	t.Run("HTTP CONNECT without credentials, data after", func(t *testing.T) {
		h := &harness{echo: echoServer(t), resolve: resolve, httpConnect: true}
		c := serve(t, h)

		// More early data than the head reader buffers, so some stays in the socket.
		request := append([]byte("CONNECT 93.184.216.34:443 HTTP/1.1\r\nHost: 93.184.216.34:443\r\n\r\n"),
			bytes.Repeat([]byte{0x16}, 8<<10)...)

		if _, err := c.Write(request); err != nil {
			t.Fatal(err)
		}

		if err := <-h.done; err == nil {
			t.Fatal("refusal reported success")
		}

		rest, err := io.ReadAll(c)
		if err != nil || !strings.HasPrefix(string(rest), "HTTP/1.1 407 ") || !strings.HasSuffix(string(rest), "\r\n\r\n") {
			t.Fatalf("response %q: %v", rest, err)
		}
	})
}

// requireOnlyThen: the connection holds exactly want, then a clean end.
func requireOnlyThen(t *testing.T, c net.Conn, want []byte) {
	t.Helper()

	got, err := io.ReadAll(c)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %v (%v), want %v and the end", got, err, want)
	}
}
