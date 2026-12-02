//go:build linux

package helperipc

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func requireSlotsEmpty(t *testing.T, slots *connectionSlots) {
	t.Helper()

	if len(slots.pending) != 0 || len(slots.general) != 0 || len(slots.control) != 0 {
		t.Fatal("connection slot leaked")
	}
}

// A connection that has not sent its whole request is closed by shutdown, well before its read
// deadline, and gets no reply.
func TestPendingReadCanceledOnShutdown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload []byte
	}{
		{"idle", nil},
		{"partial frame", []byte{0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client := unixPair(t)

			if len(tc.payload) > 0 {
				if _, err := client.Write(tc.payload); err != nil {
					t.Fatal(err)
				}
			}

			slots := newConnectionSlots(1, 1, 1)

			pool := newPendingReadPool(slots)

			pending := pool.admit(context.Background(), server)
			if pending == nil {
				t.Fatal("pending slot unavailable")
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			done := make(chan struct{})

			go func() {
				defer close(done)
				handle(ctx, server, uint32(os.Getuid()), ServerOptions{}, slots, pending)
			}()

			select {
			case <-done:
				t.Fatal("handle returned before shutdown")
			case <-time.After(100 * time.Millisecond):
			}

			if len(slots.pending) != 1 {
				t.Fatal("pending slot not held")
			}

			cancel()

			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("pending read survived shutdown")
			}

			requireSlotsEmpty(t, slots)
			requireStreamsClosed(t, client)
		})
	}
}

// Once its request is read, an operation finishes and answers even if shutdown begins meanwhile.
func TestShutdownKeepsAdmittedRequest(t *testing.T) {
	server, client := unixPair(t)
	slots := newConnectionSlots(1, 1, 1)

	pool := newPendingReadPool(slots)

	pending := pool.admit(context.Background(), server)
	if pending == nil {
		t.Fatal("pending slot unavailable")
	}

	entered := make(chan struct{})
	finish := make(chan struct{})

	scan := func(context.Context) ([]RecoveryItem, error) {
		close(entered)
		<-finish

		return nil, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})

	go func() {
		defer close(done)
		handle(ctx, server, uint32(os.Getuid()), ServerOptions{Scan: scan}, slots, pending)
	}()

	if err := WriteFrame(client, Request{Version: Version, Operation: OpRecoverScan}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("operation not started")
	}

	cancel()
	time.Sleep(100 * time.Millisecond)
	close(finish)

	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))

	var resp Response
	if err := ReadFrame(client, &resp); err != nil || !resp.OK || resp.Operation != OpRecoverScan {
		t.Fatalf("admitted operation lost its answer: %+v %v", resp, err)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handle did not return")
	}

	requireSlotsEmpty(t, slots)
}

// A listener failure is returned only after the streams it served are closed and their capacity
// released; the caller's context is left alone.
func TestServeListenerFailureCancelsStreams(t *testing.T) {
	requireUnprivileged(t)

	f, backend, leases := newScalableAdmittedProfiles(t, 1)
	lease := leases[0]

	backend.byNamespace[lease.info.Namespace].window = 12 * time.Second

	now := time.Now()
	lease.state.preparedLease.monitor = egressMonitorHealth{observedAt: now, checkedAt: now,
		expiresAt: now.Add(verifiedProbeEvidenceTTL)}

	echo := newProxyEcho(t)

	var dial proxyDialRecorder

	opts := ServerOptions{
		Verifier:  f.verifier,
		Labs:      f.labs,
		RuntimeID: multiProbeTestRuntimeID,
		ProxyUID:  1001,
		ProxyDial: dial.dialer(echo),
	}

	dir, err := os.MkdirTemp("", "elipc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	path := filepath.Join(dir, "helper.sock")

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	served := make(chan error, 1)

	go func() { served <- ServeWith(ctx, listener, uint32(os.Getuid()), opts) }()

	intent, err := helperauth.NewOpenProxyStreamIntent(profileProxyBinding(t, lease.info), testProxyDestination)
	if err != nil {
		t.Fatal(err)
	}

	openCtx, cancelOpen := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelOpen()

	conn, ack, err := OpenProxyStream(openCtx, path, *f.mint(intent).Capability)
	if conn != nil {
		t.Cleanup(func() { _ = conn.Close() })
	}

	if err != nil || !ack.OK {
		t.Fatalf("stream refused: %+v %v", ack, err)
	}

	echoOnce(t, conn, "before listener failure")

	plane := lease.state.proxyPlane.Load()
	if plane == nil {
		t.Fatal("missing plane")
	}

	_ = listener.Close()

	select {
	case err := <-served:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("expected the listener failure, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeWith waited on a running stream")
	}

	if ctx.Err() != nil {
		t.Fatal("caller context canceled")
	}

	requireStreamsClosed(t, conn)

	if plane.ctx.Err() == nil {
		t.Fatal("plane survived the server")
	}

	if f.labs.proxySlots.count() != 0 {
		t.Fatal("stream capacity leaked")
	}
}
