package helperipc

import "testing"

const (
	capacityProfileA = "profile_00000000000000aa"
	capacityProfileB = "profile_00000000000000bb"
)

func TestProxyCapacityConcurrentAdmission(t *testing.T) {
	var capacity proxyStreamCapacity

	const attempts = 128

	type result struct {
		profile string
		release func()
		ok      bool
	}

	start := make(chan struct{})
	results := make(chan result, attempts)

	for i := range attempts {
		profile := capacityProfileA
		if i%2 != 0 {
			profile = capacityProfileB
		}

		go func(profileID string) {
			<-start

			release, ok := capacity.tryAcquire(profileID, 2)
			results <- result{profile: profileID, release: release, ok: ok}
		}(profile)
	}

	close(start)

	var admitted []result

	expected := make(map[string]int32)

	for range attempts {
		if r := <-results; r.ok {
			admitted = append(admitted, r)
			expected[r.profile]++
		}
	}

	defer func() {
		for _, r := range admitted {
			r.release()
		}
	}()

	if len(admitted) != maxProxyStreams {
		t.Fatalf("admitted %d streams", len(admitted))
	}

	snapshot := capacity.snapshot()
	if snapshot.total != maxProxyStreams {
		t.Fatal("global capacity mismatch")
	}

	for profile, count := range expected {
		if snapshot.byProfile[profile] != count {
			t.Fatal("profile capacity mismatch")
		}
	}

	for _, r := range admitted {
		r.release()
	}

	if snapshot = capacity.snapshot(); snapshot.total != 0 || len(snapshot.byProfile) != 0 {
		t.Fatal("capacity leaked")
	}
}

func TestProxyCapacityReleaseOnce(t *testing.T) {
	var capacity proxyStreamCapacity

	first, ok := capacity.tryAcquire(capacityProfileA, 1)
	if !ok {
		t.Fatal("first slot refused")
	}

	first()

	second, ok := capacity.tryAcquire(capacityProfileA, 1)
	if !ok {
		t.Fatal("replacement slot refused")
	}
	defer second()

	// An old handler cannot free the replacement's slot.
	first()
	first()

	if snapshot := capacity.snapshot(); snapshot.total != 1 || snapshot.byProfile[capacityProfileA] != 1 {
		t.Fatal("stale release changed capacity")
	}
}

func TestProxyCapacitySnapshotIsIndependent(t *testing.T) {
	var capacity proxyStreamCapacity

	release, ok := capacity.tryAcquire(capacityProfileA, 1)
	if !ok {
		t.Fatal("slot refused")
	}
	defer release()

	snapshot := capacity.snapshot()
	delete(snapshot.byProfile, capacityProfileA)
	snapshot.byProfile[capacityProfileB] = 100

	if current := capacity.snapshot(); current.total != 1 || current.byProfile[capacityProfileA] != 1 ||
		current.byProfile[capacityProfileB] != 0 {
		t.Fatal("snapshot mutated capacity")
	}
}

func TestProxyCapacityRejectsInvalidProfile(t *testing.T) {
	var capacity proxyStreamCapacity

	for _, profile := range []string{"", "invalid", "../../foreign"} {
		if release, ok := capacity.tryAcquire(profile, 1); ok {
			release()
			t.Fatal("invalid profile admitted")
		}
	}

	if capacity.count() != 0 {
		t.Fatal("invalid request consumed capacity")
	}
}
