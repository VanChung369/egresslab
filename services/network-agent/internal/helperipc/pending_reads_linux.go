//go:build linux

package helperipc

import (
	"context"
	"net"
	"sync"
	"time"
)

const (
	pendingReclaimAge  = 500 * time.Millisecond
	pendingReclaimWait = 100 * time.Millisecond
)

// pendingReadPool tracks the connections holding a pending slot. When the pool is full, a new
// connection from the allowed UID may reclaim the slot of the oldest one still reading its request
// after pendingReclaimAge, but only once that one's handler has given it back.
type pendingReadPool struct {
	mu     sync.Mutex
	slots  *connectionSlots
	active map[*pendingRead]struct{}
}

type pendingRead struct {
	pool        *pendingReadPool
	conn        *net.UnixConn
	releaseSlot func()
	done        chan struct{}
	once        sync.Once

	// Guarded by pool.mu.
	started   time.Time
	completed bool
	evicted   bool
}

func newPendingReadPool(slots *connectionSlots) *pendingReadPool {
	return &pendingReadPool{slots: slots, active: make(map[*pendingRead]struct{})}
}

func (p *pendingReadPool) tryTrackLocked(conn *net.UnixConn) *pendingRead {
	release, ok := p.slots.tryPending()
	if !ok {
		return nil
	}

	r := &pendingRead{pool: p, conn: conn, started: time.Now(), releaseSlot: release, done: make(chan struct{})}
	p.active[r] = struct{}{}

	return r
}

// admitPeer checks the peer before it may reclaim another connection's slot.
func (p *pendingReadPool) admitPeer(ctx context.Context, conn *net.UnixConn, allowedUID uint32) *pendingRead {
	uid, err := peerUID(conn)
	if err != nil || uid != allowedUID {
		return nil
	}

	return p.admit(ctx, conn)
}

func (p *pendingReadPool) admit(ctx context.Context, conn *net.UnixConn) *pendingRead {
	if ctx.Err() != nil {
		return nil
	}

	p.mu.Lock()

	if r := p.tryTrackLocked(conn); r != nil {
		p.mu.Unlock()
		return r
	}

	now := time.Now()

	var oldest *pendingRead

	for r := range p.active {
		if r.completed || r.evicted || now.Sub(r.started) < pendingReclaimAge {
			continue
		}

		if oldest == nil || r.started.Before(oldest.started) {
			oldest = r
		}
	}

	if oldest == nil {
		p.mu.Unlock()
		return nil
	}

	// Decided before the close: from here its request is never dispatched.
	oldest.evicted = true
	p.mu.Unlock()

	_ = oldest.conn.Close()

	timer := time.NewTimer(pendingReclaimWait)
	defer timer.Stop()

	// The slot is never released by force; only its handler gives it back.
	select {
	case <-oldest.done:
	case <-ctx.Done():
		return nil
	case <-timer.C:
		return nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if ctx.Err() != nil {
		return nil
	}

	return p.tryTrackLocked(conn)
}

// complete reports whether the request may be handled; an eviction decided first forbids it.
func (r *pendingRead) complete() bool {
	r.pool.mu.Lock()
	defer r.pool.mu.Unlock()

	if r.evicted {
		return false
	}

	r.completed = true

	return true
}

func (r *pendingRead) release() {
	r.once.Do(func() {
		r.pool.mu.Lock()
		defer r.pool.mu.Unlock()

		delete(r.pool.active, r)
		r.releaseSlot()
		close(r.done)
	})
}
