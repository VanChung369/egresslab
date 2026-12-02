package helperipc

import "sync"

// connectionSlots admits the helper's IPC connections in two steps. A connection holds a pending slot
// while its peer is checked and its request read; only then is its kind known, and it moves to a pool
// of its own: proxy streams to the general pool, control requests (a release, a revocation, a
// recovery) to a reserve the streams can never take, and to the general pool only once that is full.
type connectionSlots struct {
	pending chan struct{}
	general chan struct{}
	control chan struct{}
}

func newConnectionSlots(pending, general, control int) *connectionSlots {
	return &connectionSlots{
		pending: make(chan struct{}, pending),
		general: make(chan struct{}, general),
		control: make(chan struct{}, control),
	}
}

func take(pool chan struct{}) (func(), bool) {
	select {
	case pool <- struct{}{}:
	default:
		return nil, false
	}

	var once sync.Once

	return func() { once.Do(func() { <-pool }) }, true
}

func (s *connectionSlots) tryPending() (func(), bool) { return take(s.pending) }

func (s *connectionSlots) tryStream() (func(), bool) { return take(s.general) }

func (s *connectionSlots) tryControl() (func(), bool) {
	if release, ok := take(s.control); ok {
		return release, true
	}

	return take(s.general)
}
