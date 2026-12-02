package helperipc

import (
	"fmt"
	"testing"
)

func TestProxyCapacityFairShares(t *testing.T) {
	for _, slots := range []int{1, 2, 4, 8} {
		t.Run(fmt.Sprint(slots), func(t *testing.T) {
			var capacity proxyStreamCapacity

			reserved, burst, ok := proxyCapacityShares(slots)
			if !ok {
				t.Fatal("invalid capacity policy")
			}

			acquire := func(profile string) {
				t.Helper()

				release, ok := capacity.tryAcquire(profile, slots)
				if !ok {
					t.Fatal("expected available slot")
				}

				t.Cleanup(release)
			}

			profile := func(i int) string { return fmt.Sprintf("profile_%016x", i) }

			// One profile takes its reserved share and the whole shared pool.
			for range reserved + burst {
				acquire(profile(1))
			}

			if release, ok := capacity.tryAcquire(profile(1), slots); ok {
				release()
				t.Fatal("profile exceeded its share")
			}

			// Every other profile still has its reserved share.
			for i := 2; i <= slots; i++ {
				for range reserved {
					acquire(profile(i))
				}
			}

			snapshot := capacity.snapshot()
			if snapshot.total != maxProxyStreams {
				t.Fatal("incorrect total capacity")
			}

			for i := 2; i <= slots; i++ {
				if snapshot.byProfile[profile(i)] != reserved {
					t.Fatal("reserved capacity unavailable")
				}
			}
		})
	}
}

func TestProxyCapacitySharedBurstPool(t *testing.T) {
	var capacity proxyStreamCapacity

	const slots = 4

	acquire := func(profile string, count int) {
		t.Helper()

		for range count {
			release, ok := capacity.tryAcquire(profile, slots)
			if !ok {
				t.Fatal("slot refused")
			}

			t.Cleanup(release)
		}
	}

	const (
		a = "profile_00000000000000aa"
		b = "profile_00000000000000bb"
		c = "profile_00000000000000cc"
		d = "profile_00000000000000dd"
	)

	// Four slots: 4 reserved each, 16 shared.
	acquire(a, 14) // 4 + 10 burst
	acquire(b, 10) // 4 + 6 burst
	acquire(c, 4)

	if capacity.count() != 28 {
		t.Fatal("incorrect initial capacity")
	}

	// Four slots remain in all, but the shared pool is used up: C may not take them.
	if release, ok := capacity.tryAcquire(c, slots); ok {
		release()
		t.Fatal("shared burst pool exceeded")
	}

	acquire(d, 4)

	if capacity.count() != maxProxyStreams {
		t.Fatal("reserved capacity was lost")
	}
}

func TestProxyCapacityInvalidSlotLimit(t *testing.T) {
	var capacity proxyStreamCapacity

	for _, slots := range []int{-1, 0, maxManagedLabs + 1} {
		if release, ok := capacity.tryAcquire(capacityProfileA, slots); ok {
			release()
			t.Fatal("invalid slot limit accepted")
		}
	}
}

func TestProxyCapacityShares(t *testing.T) {
	for _, tt := range []struct {
		slots           int
		reserved, burst int32
	}{{1, 32, 0}, {2, 8, 16}, {4, 4, 16}, {8, 2, 16}} {
		reserved, burst, ok := proxyCapacityShares(tt.slots)
		if !ok || reserved != tt.reserved || burst != tt.burst || reserved*int32(tt.slots)+burst != maxProxyStreams {
			t.Fatalf("%d slots: reserved %d, burst %d", tt.slots, reserved, burst)
		}
	}
}
