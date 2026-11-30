package helperipc

import (
	"sync"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

// One barrier per exact release binding: another generation or reservation of the same profile is
// not held back. Counted, since several releases of one reservation may wait at once.
type proxyReleaseBarriers struct {
	mu      sync.RWMutex
	waiters map[helperauth.Intent]int
}

// begin returns the end of this barrier; calling it again does nothing.
func (b *proxyReleaseBarriers) begin(intent helperauth.Intent) func() {
	b.mu.Lock()

	if b.waiters == nil {
		b.waiters = make(map[helperauth.Intent]int)
	}

	b.waiters[intent]++
	b.mu.Unlock()

	var once sync.Once

	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()

			b.waiters[intent]--

			if b.waiters[intent] == 0 {
				delete(b.waiters, intent)
			}
		})
	}
}

func (b *proxyReleaseBarriers) waiting(intent helperauth.Intent) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()

	return b.waiters[intent] > 0
}

// submit queues r unless the plane's release is waiting; a barrier begun after the check sees the
// request in the queue.
func (b *proxyReleaseBarriers) submit(plane *proxyPlane, r *proxyRequest) (bool, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	if b.waiters[plane.revocationIntent] > 0 {
		return false, errLabBusy
	}

	return plane.submit(r), nil
}

// proxyRequestReleaseBinding is the release intent of a stream request's reservation.
func proxyRequestReleaseBinding(intent helperauth.Intent) (helperauth.Intent, error) {
	if !helperauth.ValidOpenProxyStreamIntent(intent) {
		return helperauth.Intent{}, errLabInvalid
	}

	binding := intent
	binding.Operation = helperauth.OpPrepareEgressLease
	binding.DestinationIPv4 = ""
	binding.DestinationPort = 0

	return helperauth.NewRevokeEgressLeaseIntent(binding)
}
