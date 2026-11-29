package socks5

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// curl, a real client, through ServeHTTPConnect: its CONNECT heads (HTTP/1.1 and HTTP/1.0, a name
// and an address) pass the strict reader, and without credentials it gets the 407 challenge.
func TestHTTPConnectWithCurl(t *testing.T) {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("curl not found")
	}

	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "through the tunnel")
	}))
	t.Cleanup(page.Close)

	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// Every destination leads to the local page; names resolve to a public address first.
	dial := func(context.Context, netip.AddrPort) (Stream, error) {
		c, err := net.Dial("tcp4", page.Listener.Addr().String())
		if err != nil {
			return nil, err
		}

		return tcpStream{c.(*net.TCPConn)}, nil
	}

	resolve := func(context.Context, string) (netip.Addr, error) { return netip.MustParseAddr("93.184.216.34"), nil }

	go func() {
		for {
			c, err := l.AcceptTCP()
			if err != nil {
				return
			}

			go func() { _ = ServeHTTPConnect(ctx, c, testUser, testPass, dial, resolve) }()
		}
	}()

	// No proxy settings from the environment: only -x counts.
	var env []string
	for _, kv := range os.Environ() {
		if !strings.Contains(strings.ToLower(strings.SplitN(kv, "=", 2)[0]), "proxy") {
			env = append(env, kv)
		}
	}

	run := func(args ...string) (string, error) {
		t.Helper()

		runCtx, stop := context.WithTimeout(ctx, 20*time.Second)
		defer stop()

		// -q first: no .curlrc, whose noproxy could bypass the listener.
		cmd := exec.CommandContext(runCtx, curl, append([]string{"-q", "-s", "-S", "--max-time", "10"}, args...)...)
		cmd.Env = env

		out, err := cmd.Output()

		return string(out), err
	}

	proxy := "127.0.0.1:" + strings.Split(l.Addr().String(), ":")[1]
	user := testUser + ":" + testPass

	for name, args := range map[string][]string{
		"HTTP/1.1, a name":     {"-p", "-x", "http://" + proxy, "--proxy-user", user, "http://example.com:8080/"},
		"HTTP/1.1, an address": {"-p", "-x", "http://" + proxy, "--proxy-user", user, "http://93.184.216.34:8080/"},
		"HTTP/1.0":             {"-p", "--proxy1.0", proxy, "--proxy-user", user, "http://example.com:8080/"},
	} {
		if out, err := run(args...); err != nil || out != "through the tunnel" {
			t.Fatalf("%s: %q %v", name, out, err)
		}
	}

	out, err := run("-p", "-x", "http://"+proxy, "-o", os.DevNull, "-w", "%{http_connect}", "http://example.com:8080/")
	if err == nil || out != "407" {
		t.Fatalf("without credentials: %q %v", out, err)
	}
}
