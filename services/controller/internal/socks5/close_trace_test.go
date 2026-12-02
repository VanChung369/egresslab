package socks5

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type traceBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *traceBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *traceBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func traceTo(t *testing.T, value string) *traceBuffer {
	t.Helper()
	t.Setenv("EGRESSLAB_TRACE_CLOSE", value)

	b := &traceBuffer{}
	saved := closeTraceOutput
	closeTraceOutput = b
	t.Cleanup(func() { closeTraceOutput = saved })

	return b
}

func waitRelay(t *testing.T, done chan error) {
	t.Helper()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay did not end")
	}
}

var traceLine = regexp.MustCompile(`^close_trace pid=(\d+) port=(\d+) at=(\S+) elapsed=(\S+) event=([a-z-]+)$`)

func traceEvents(t *testing.T, b *traceBuffer, client *net.TCPConn) []string {
	t.Helper()

	text := b.String()
	if strings.Contains(text, "127.0.0.1") || strings.Contains(text, "93.184.216.34") {
		t.Fatalf("the trace holds an address:\n%s", text)
	}

	var events []string

	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		m := traceLine.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("trace line %q", line)
		}

		if m[1] != strconv.Itoa(os.Getpid()) || m[2] != strconv.Itoa(client.LocalAddr().(*net.TCPAddr).Port) {
			t.Fatalf("trace line %q: wrong pid or port", line)
		}

		if _, err := time.Parse(time.RFC3339Nano, m[3]); err != nil {
			t.Fatalf("trace line %q: %v", line, err)
		}

		if _, err := time.ParseDuration(m[4]); err != nil {
			t.Fatalf("trace line %q: %v", line, err)
		}

		events = append(events, m[5])
	}

	end := slices.Index(events, "relay-return")
	if len(events) < 2 || events[0] != "relay-start" || end < 0 || slices.Index(events[end+1:], "relay-return") >= 0 {
		t.Fatalf("events %v: want relay-start first and relay-return once", events)
	}

	for _, event := range events[end+1:] {
		if event != "target-close-return" && event != "target-done" {
			t.Fatalf("events %v: %s after relay-return", events, event)
		}
	}

	return events
}

func waitTrace(t *testing.T, b *traceBuffer, event string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for !strings.Contains(b.String(), "event="+event+"\n") {
		if time.Now().After(deadline) {
			t.Fatalf("no %s in the trace:\n%s", event, b.String())
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func requireOrder(t *testing.T, events []string, want ...string) {
	t.Helper()

	last := -1

	for _, event := range want {
		i := slices.Index(events, event)
		if i < 0 || slices.Index(events[i+1:], event) >= 0 || i < last {
			t.Fatalf("events %v: want %v once each, in that order", events, want)
		}

		last = i
	}
}

func requireAbsent(t *testing.T, events []string, absent ...string) {
	t.Helper()

	for _, event := range absent {
		if slices.Contains(events, event) {
			t.Fatalf("events %v: unexpected %s", events, event)
		}
	}
}

func TestCloseTraceSilentDestinationAfterClientFin(t *testing.T) {
	saved := downloadIdleAfterFin
	downloadIdleAfterFin = 300 * time.Millisecond
	t.Cleanup(func() { downloadIdleAfterFin = saved })

	b := traceTo(t, "1")
	c, done := connectThrough(t, destinationAfterClientFin(t, 0, 0, time.Minute))

	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	waitRelay(t, done)
	waitTrace(t, b, "target-close-return")

	events := traceEvents(t, b, c)
	requireOrder(t, events, "client-fin", "download-idle-timer-armed", "target-closewrite-start",
		"target-closewrite-return", "relay-return")
	requireOrder(t, events, "download-idle-timeout", "target-close-start", "target-close-return")
	requireOrder(t, events, "download-idle-timeout", "relay-return")
	requireAbsent(t, events, "target-read-eof", "client-closewrite-return", "target-closewrite-error")
}

func TestCloseTraceDestinationFinishes(t *testing.T) {
	b := traceTo(t, "1")
	echo := echoServer(t)

	c, done := connectThrough(t, func(context.Context, netip.AddrPort) (Stream, error) {
		conn, err := net.Dial("tcp4", echo)
		if err != nil {
			return nil, err
		}

		return tcpStream{conn.(*net.TCPConn)}, nil
	})

	if _, err := c.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}

	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if data, err := io.ReadAll(c); err != nil || string(data) != "hi" {
		t.Fatalf("download: %q %v", data, err)
	}

	waitRelay(t, done)

	events := traceEvents(t, b, c)
	requireOrder(t, events, "client-fin", "target-closewrite-start", "target-closewrite-return")
	requireOrder(t, events, "target-read-eof", "client-closewrite-return", "relay-return")
	requireAbsent(t, events, "download-idle-timeout", "target-close-start", "target-closewrite-error",
		"target-fin-frame")
}

// finFrameStream reads like a runtime stream whose EOF came with the helper's FIN frame.
type finFrameStream struct {
	tcpStream
	fin *atomic.Bool
}

func (s finFrameStream) Read(p []byte) (int, error) {
	n, err := s.tcpStream.Read(p)
	if errors.Is(err, io.EOF) {
		s.fin.Store(true)
	}

	return n, err
}

func (s finFrameStream) ReadEndedByFin() bool { return s.fin.Load() }

func TestCloseTraceFinFrame(t *testing.T) {
	b := traceTo(t, "1")
	echo := echoServer(t)

	c, done := connectThrough(t, func(context.Context, netip.AddrPort) (Stream, error) {
		conn, err := net.Dial("tcp4", echo)
		if err != nil {
			return nil, err
		}

		return finFrameStream{tcpStream{conn.(*net.TCPConn)}, &atomic.Bool{}}, nil
	})

	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadAll(c); err != nil {
		t.Fatal(err)
	}

	waitRelay(t, done)

	requireOrder(t, traceEvents(t, b, c), "target-fin-frame", "target-read-eof", "client-closewrite-return")
}

func TestCloseTraceBlockedFin(t *testing.T) {
	saved := downloadIdleAfterFin
	downloadIdleAfterFin = 300 * time.Millisecond
	t.Cleanup(func() { downloadIdleAfterFin = saved })

	b := traceTo(t, "1")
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

	waitRelay(t, done)
	waitTrace(t, b, "target-close-return")

	events := traceEvents(t, b, c)
	requireOrder(t, events, "client-fin", "target-closewrite-start", "download-idle-timeout", "target-close-start",
		"target-closewrite-error", "relay-return")
	requireOrder(t, events, "target-close-start", "target-close-return")
	requireAbsent(t, events, "target-closewrite-return")
}

func TestCloseTraceStreamEndedInRuntime(t *testing.T) {
	b := traceTo(t, "1")
	echo := echoServer(t)
	ended := make(chan struct{})

	c, done := connectThrough(t, func(context.Context, netip.AddrPort) (Stream, error) {
		conn, err := net.Dial("tcp4", echo)
		if err != nil {
			return nil, err
		}

		return endingStream{tcpStream{conn.(*net.TCPConn)}, ended}, nil
	})

	close(ended)
	waitRelay(t, done)

	events := traceEvents(t, b, c)
	requireOrder(t, events, "relay-start", "target-done", "relay-return")
	requireAbsent(t, events, "client-fin", "target-read-eof", "download-idle-timeout")
}

func TestCloseTraceOff(t *testing.T) {
	for _, value := range []string{"", "0", "true"} {
		t.Run(value, func(t *testing.T) {
			b := traceTo(t, value)
			echo := echoServer(t)

			c, done := connectThrough(t, func(context.Context, netip.AddrPort) (Stream, error) {
				conn, err := net.Dial("tcp4", echo)
				if err != nil {
					return nil, err
				}

				return tcpStream{conn.(*net.TCPConn)}, nil
			})

			if err := c.CloseWrite(); err != nil {
				t.Fatal(err)
			}

			waitRelay(t, done)

			if text := b.String(); text != "" {
				t.Fatalf("tracing %q wrote %q", value, text)
			}
		})
	}
}
