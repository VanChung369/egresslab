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

// proxyCapacityShares splits the helper's streams for tunnelSlots profiles: each keeps a reserved
// share, and the rest is a burst pool they share. One slot keeps all of them; two give 8 each and 16
// shared, so one profile reaches 24 and never all 32.
func proxyCapacityShares(tunnelSlots int) (reserved, burst int32, ok bool) {
	if tunnelSlots < 1 || tunnelSlots > maxManagedLabs {
		return 0, 0, false
	}

	if tunnelSlots == 1 {
		return maxProxyStreams, 0, true
	}

	reserved = int32(maxProxyStreams / (2 * tunnelSlots))
	burst = int32(maxProxyStreams) - reserved*int32(tunnelSlots)

	return reserved, burst, true
}

func (c *proxyStreamCapacity) tryAcquire(profileID string, tunnelSlots int) (func(), bool) {
	if !helperauth.ValidProfileID(profileID) {
		return nil, false
	}

	reserved, burstLimit, ok := proxyCapacityShares(tunnelSlots)
	if !ok {
		return nil, false
	}

	c.mu.Lock()

	if c.total >= maxProxyStreams {
		c.mu.Unlock()
		return nil, false
	}

	// Within its reserved share a profile takes nothing from the burst pool. The pool's use is summed
	// from the counts themselves, at most 32 entries, so no second counter can drift from them.
	if c.byProfile[profileID] >= reserved {
		var burstUsed int32

		for _, count := range c.byProfile {
			burstUsed += max(0, count-reserved)
		}

		if burstUsed >= burstLimit {
			c.mu.Unlock()
			return nil, false
		}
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
