//go:build linux

package helperipc

import (
	"context"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func agePendingRead(pool *pendingReadPool, r *pendingRead, age time.Duration) {
	pool.mu.Lock()
	r.started = time.Now().Add(-age)
	pool.mu.Unlock()
}

func pendingReadEvicted(pool *pendingReadPool, r *pendingRead) bool {
	pool.mu.Lock()
	defer pool.mu.Unlock()

	return r.evicted
}

func requirePoolEmpty(t *testing.T, pool *pendingReadPool) {
	t.Helper()

	pool.mu.Lock()
	tracked := len(pool.active)
	pool.mu.Unlock()

	if tracked != 0 {
		t.Fatal("a pending read is still tracked")
	}

	requireSlotsEmpty(t, pool.slots)
}

func awaitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal(what + " did not return")
	}
}

func TestPendingAdmissionReclaimsStalledRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	slots := newConnectionSlots(1, 1, 1)
	pool := newPendingReadPool(slots)

	oldServer, oldClient := unixPair(t)

	old := pool.admit(ctx, oldServer)
	if old == nil {
		t.Fatal("old connection refused")
	}

	agePendingRead(pool, old, pendingReclaimAge+time.Second)

	oldDone := make(chan struct{})

	go func() {
		defer close(oldDone)
		handle(ctx, oldServer, uint32(os.Getuid()), ServerOptions{}, slots, old)
	}()

	newServer, newClient := unixPair(t)

	fresh := pool.admit(ctx, newServer)
	if fresh == nil {
		t.Fatal("stalled connection was not reclaimed")
	}

	awaitDone(t, oldDone, "the reclaimed handler")
	requireStreamsClosed(t, oldClient)

	if len(slots.pending) != 1 {
		t.Fatal("incorrect pending accounting")
	}

	newDone := make(chan struct{})

	go func() {
		defer close(newDone)
		handle(ctx, newServer, uint32(os.Getuid()), ServerOptions{}, slots, fresh)
	}()

	_ = newClient.SetDeadline(time.Now().Add(2 * time.Second))

	if err := WriteFrame(newClient, Request{Version: Version, Operation: OpHelperInfo}); err != nil {
		t.Fatal(err)
	}

	var resp Response
	if err := ReadFrame(newClient, &resp); err != nil || !resp.OK || resp.Operation != OpHelperInfo {
		t.Fatalf("new request failed: %+v %v", resp, err)
	}

	awaitDone(t, newDone, "the new handler")
	requirePoolEmpty(t, pool)
}

// A connection younger than pendingReclaimAge, or one whose request is read, is never reclaimed.
func TestPendingAdmissionProtectsRequests(t *testing.T) {
	for _, mode := range []string{"young", "completed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()

			slots := newConnectionSlots(1, 1, 1)
			pool := newPendingReadPool(slots)

			server, _ := unixPair(t)

			old := pool.admit(ctx, server)
			if old == nil {
				t.Fatal("old connection refused")
			}

			defer old.release()
			defer server.Close()

			if mode == "completed" {
				agePendingRead(pool, old, time.Minute)

				if !old.complete() {
					t.Fatal("completion refused")
				}
			}

			next, _ := unixPair(t)

			if admitted := pool.admit(ctx, next); admitted != nil {
				admitted.release()
				t.Fatal("protected connection was evicted")
			}

			if pendingReadEvicted(pool, old) || len(slots.pending) != 1 {
				t.Fatal("protected pending slot changed")
			}
		})
	}
}

// Closing a socket does not give its slot back: only the handler does.
func TestPendingReclaimWaitsForHandlerRelease(t *testing.T) {
	ctx := context.Background()

	slots := newConnectionSlots(1, 1, 1)
	pool := newPendingReadPool(slots)

	server, client := unixPair(t)

	old := pool.admit(ctx, server)
	if old == nil {
		t.Fatal("connection refused")
	}

	defer old.release()

	agePendingRead(pool, old, time.Minute)

	next, _ := unixPair(t)

	if admitted := pool.admit(ctx, next); admitted != nil {
		admitted.release()
		t.Fatal("slot was released by force")
	}

	if len(slots.pending) != 1 {
		t.Fatal("old slot was freed prematurely")
	}

	requireStreamsClosed(t, client)

	if old.complete() {
		t.Fatal("evicted request was allowed to execute")
	}

	old.release()
	requirePoolEmpty(t, pool)
}

// Eviction decided after the frame arrived: the request is neither handled nor answered.
func TestPendingReclaimNeverDispatchesEvicted(t *testing.T) {
	server, client := unixPair(t)

	slots := newConnectionSlots(1, 1, 1)
	pool := newPendingReadPool(slots)

	pending := pool.admit(context.Background(), server)
	if pending == nil {
		t.Fatal("pending slot unavailable")
	}

	var scans atomic.Int32

	scan := func(context.Context) ([]RecoveryItem, error) {
		scans.Add(1)
		return nil, nil
	}

	if err := WriteFrame(client, Request{Version: Version, Operation: OpRecoverScan}); err != nil {
		t.Fatal(err)
	}

	pool.mu.Lock()
	pending.evicted = true
	pool.mu.Unlock()

	done := make(chan struct{})

	go func() {
		defer close(done)
		handle(context.Background(), server, uint32(os.Getuid()), ServerOptions{Scan: scan}, slots, pending)
	}()

	awaitDone(t, done, "the evicted handler")
	requireStreamsClosed(t, client)

	if scans.Load() != 0 {
		t.Fatal("an evicted request was handled")
	}

	requirePoolEmpty(t, pool)
}

// A peer of another UID takes no slot and reclaims none.
func TestPendingAdmissionChecksPeerFirst(t *testing.T) {
	ctx := context.Background()
	allowed := uint32(os.Getuid())

	slots := newConnectionSlots(1, 1, 1)
	pool := newPendingReadPool(slots)

	stranger, _ := unixPair(t)

	if r := pool.admitPeer(ctx, stranger, allowed+1); r != nil {
		r.release()
		t.Fatal("an unauthorized peer took a pending slot")
	}

	if len(slots.pending) != 0 {
		t.Fatal("an unauthorized peer holds a slot")
	}

	server, _ := unixPair(t)

	old := pool.admitPeer(ctx, server, allowed)
	if old == nil {
		t.Fatal("the allowed peer was refused")
	}

	defer old.release()

	agePendingRead(pool, old, time.Minute)

	if r := pool.admitPeer(ctx, stranger, allowed+1); r != nil || pendingReadEvicted(pool, old) {
		t.Fatal("an unauthorized peer reclaimed a slot")
	}

	next, _ := unixPair(t)

	if r := pool.admitPeer(ctx, next, allowed); r != nil {
		r.release()
		t.Fatal("slot was released by force")
	}

	if !pendingReadEvicted(pool, old) {
		t.Fatal("the allowed peer did not reclaim the stalled slot")
	}

	old.release()
	requirePoolEmpty(t, pool)
}

func TestPendingAdmissionEvictsOldest(t *testing.T) {
	ctx := context.Background()

	slots := newConnectionSlots(2, 1, 1)
	pool := newPendingReadPool(slots)

	reads := make([]*pendingRead, 2)

	for i := range reads {
		server, _ := unixPair(t)

		if reads[i] = pool.admit(ctx, server); reads[i] == nil {
			t.Fatal("connection refused")
		}

		defer reads[i].release()
	}

	agePendingRead(pool, reads[0], 2*time.Second)
	agePendingRead(pool, reads[1], time.Second)

	next, _ := unixPair(t)

	if r := pool.admit(ctx, next); r != nil {
		r.release()
		t.Fatal("slot was released by force")
	}

	if !pendingReadEvicted(pool, reads[0]) || pendingReadEvicted(pool, reads[1]) {
		t.Fatal("the oldest stalled read was not the one reclaimed")
	}
}

func TestPendingAdmissionAfterShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	slots := newConnectionSlots(1, 1, 1)
	pool := newPendingReadPool(slots)

	next, _ := unixPair(t)

	if r := pool.admit(ctx, next); r != nil {
		r.release()
		t.Fatal("admitted after shutdown")
	}

	server, _ := unixPair(t)

	old := pool.admit(context.Background(), server)
	if old == nil {
		t.Fatal("connection refused")
	}

	agePendingRead(pool, old, time.Minute)

	if r := pool.admit(ctx, next); r != nil || pendingReadEvicted(pool, old) || len(slots.pending) != 1 {
		t.Fatal("reclaimed after shutdown")
	}

	old.release()
	requirePoolEmpty(t, pool)
}

// Every pending slot held by a silent connection: a request still gets an answer, by reclaiming the
// oldest stalled one, and only that one is closed.
func TestServeReclaimsStalledHandshake(t *testing.T) {
	requireUnprivileged(t)

	socket := serveTest(t, uint32(os.Getuid()), nil)

	stalled := make([]*net.UnixConn, pendingConnections)

	for i := range stalled {
		conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = conn.Close() })
		stalled[i] = conn
	}

	time.Sleep(pendingReclaimAge + 200*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	resp, err := callRequest(ctx, socket, Request{Version: Version, Operation: OpPing})
	if err != nil || !resp.OK {
		t.Fatalf("request refused with a full pending pool: %+v %v", resp, err)
	}

	// Read at once: a read past its deadline returns without looking at the socket.
	deadline := time.Now().Add(100 * time.Millisecond)
	results := make(chan error, len(stalled))

	for _, conn := range stalled {
		_ = conn.SetReadDeadline(deadline)

		go func() {
			_, err := conn.Read(make([]byte, 1))
			results <- err
		}()
	}

	closed := 0

	for range stalled {
		err := <-results
		if err == nil {
			t.Fatal("a stalled connection got an answer")
		}

		var networkErr net.Error
		if !errors.As(err, &networkErr) || !networkErr.Timeout() {
			closed++
		}
	}

	if closed != 1 {
		t.Fatalf("expected one reclaimed connection, got %d", closed)
	}
}
