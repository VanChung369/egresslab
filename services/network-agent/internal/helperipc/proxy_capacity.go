package helperipc

import (
	"maps"
	"sync"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

type proxyCapacitySnapshot struct {
	total     int32
	byProfile map[string]int32
}

// proxyStreamCapacity counts each stream request from its admission until its handler returns:
// queued, dialing and relaying alike. A slot belongs to the handler, not to a tunnel or plane, so a
// recovered profile's old streams still hold its slots until they end.
type proxyStreamCapacity struct {
	mu        sync.Mutex
	total     int32
	byProfile map[string]int32
}

func (c *proxyStreamCapacity) tryAcquire(profileID string) (func(), bool) {
	if !helperauth.ValidProfileID(profileID) {
		return nil, false
	}

	c.mu.Lock()

	if c.total >= maxProxyStreams {
		c.mu.Unlock()
		return nil, false
	}

	if c.byProfile == nil {
		c.byProfile = make(map[string]int32)
	}

	c.total++
	c.byProfile[profileID]++

	c.mu.Unlock()

	var once sync.Once

	// Releasing twice frees one slot: a stale handler never frees another's.
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()

			c.total--

			if c.byProfile[profileID] == 1 {
				delete(c.byProfile, profileID)
			} else {
				c.byProfile[profileID]--
			}
		})
	}, true
}

func (c *proxyStreamCapacity) count() int32 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.total
}

func (c *proxyStreamCapacity) snapshot() proxyCapacitySnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	return proxyCapacitySnapshot{total: c.total, byProfile: maps.Clone(c.byProfile)}
}
