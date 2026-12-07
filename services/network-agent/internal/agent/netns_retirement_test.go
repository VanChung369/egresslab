package agent

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// retirementFixture: a manager over fakeNetNS whose names come in order, with markers and a short wait.
func retirementFixture(t *testing.T) (*NetNSLabManager, *fakeNetNS, *fakeIdentity) {
	t.Helper()

	fake, next := newFakeNetNS(), 0
	m := newTestLabManager(fake.run, func() (string, error) {
		next++
		return fmt.Sprintf("egresslab-lab-%016x", next), nil
	}, fake.exists)
	m.markers = testMarkers(t, 1, "1")
	m.retireWait = 30 * time.Millisecond

	return m, fake, fakeIdentityOf(m)
}

func create(t *testing.T, m *NetNSLabManager) string {
	t.Helper()

	name, err := m.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	return name
}

func (f *fakeNetNS) count(command string) int {
	n := 0

	for _, call := range f.calls {
		if len(call) >= 2 && call[1] == command {
			n++
		}
	}

	return n
}

func requireRetiring(t *testing.T, m *NetNSLabManager, name string, err error) {
	t.Helper()

	_, retiring := m.retiring[name]
	_, owned := m.owned[name]
	_, marked, _ := m.markers.read(name)

	if !errors.Is(err, ErrNetNSStateUncertain) || !retiring || owned || !marked {
		t.Fatalf("%s not kept retiring: %v (retiring %v, owned %v, marker %v)", name, err, retiring, owned, marked)
	}
}

func requireSettled(t *testing.T, m *NetNSLabManager, name string, err error) {
	t.Helper()

	_, retiring := m.retiring[name]
	_, owned := m.owned[name]
	_, marked, _ := m.markers.read(name)

	if err != nil || retiring || owned || marked {
		t.Fatalf("%s not settled: %v (retiring %v, owned %v, marker %v)", name, err, retiring, owned, marked)
	}
}

// A namespace still held after its unlink stays retiring, marker kept; a retry settles it once it died,
// without unlinking anything again.
func TestDeleteWaitsForTheNamespacesDeath(t *testing.T) {
	m, fake, id := retirementFixture(t)
	name := create(t, m)
	socketErr := errors.New("socket cleanup unavailable")
	m.abortClosingTCP = func(context.Context, string, netnsIdentity) error { return socketErr }

	id.pin(name, true)
	err := m.Delete(context.Background(), name)
	requireRetiring(t, m, name, err)
	if !errors.Is(err, socketErr) {
		t.Fatalf("unproven retirement lost the socket cleanup error: %v", err)
	}

	if _, err := m.Create(context.Background()); err != nil {
		t.Fatalf("another lab: %v", err)
	}

	id.pin(name, false)
	requireSettled(t, m, name, m.Delete(context.Background(), name))

	if fake.count("delete") != 1 {
		t.Fatalf("unlinked %d times", fake.count("delete"))
	}
}

// A name lost outside the helper: dead, it is forgotten; still held, it retires. Nothing is unlinked.
func TestNameLostOutsideTheHelper(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprint("held ", held), func(t *testing.T) {
			m, fake, id := retirementFixture(t)
			name := create(t, m)

			id.pin(name, held)
			delete(fake.present, name)

			err := m.Delete(context.Background(), name)
			if held {
				requireRetiring(t, m, name, err)
				id.pin(name, false)
				err = m.Delete(context.Background(), name)
			}

			requireSettled(t, m, name, err)

			if fake.count("delete") != 0 {
				t.Fatal("unlinked a name that was gone")
			}
		})
	}
}

// A namespace at the name that is not the one created is never unlinked, even reusing the inode and
// nsid; the record stays until the name is free and the original is proven dead.
func TestReplacedNameIsNeverDeleted(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprint("reuse ", reuse), func(t *testing.T) {
			m, fake, id := retirementFixture(t)
			name := create(t, m)

			id.replace(name, reuse)

			for range 2 {
				requireRetiring(t, m, name, m.Delete(context.Background(), name))
			}

			if fake.count("delete") != 0 {
				t.Fatal("unlinked the replacement")
			}

			delete(fake.present, name)
			requireSettled(t, m, name, m.Delete(context.Background(), name))
		})
	}
}

// A lookup that fails, or a context cancelled after the unlink, proves nothing; a retry settles.
func TestRetirementSurvivesErrors(t *testing.T) {
	t.Run("lookup error", func(t *testing.T) {
		m, fake, id := retirementFixture(t)
		name := create(t, m)

		delete(fake.present, name)
		id.heldErr = errors.New("netlink refused")
		requireRetiring(t, m, name, m.Delete(context.Background(), name))

		id.heldErr = nil
		requireSettled(t, m, name, m.Delete(context.Background(), name))
	})

	t.Run("cancelled after unlink", func(t *testing.T) {
		m, fake, id := retirementFixture(t)
		name := create(t, m)
		ctx, cancel := context.WithCancel(context.Background())
		run := m.run

		id.pin(name, true)
		m.run = func(c context.Context, args ...string) ([]byte, error) {
			out, err := run(c, args...)
			if args[1] == "delete" {
				cancel()
			}
			return out, err
		}

		requireRetiring(t, m, name, m.Delete(ctx, name))

		id.pin(name, false)
		requireSettled(t, m, name, m.Delete(context.Background(), name))

		if fake.count("delete") != 1 {
			t.Fatal("unlinked again")
		}
	})
}

// The kernel still knows the nsid, but another lab created since holds it with another inode: the
// first namespace is dead.
func TestNsidHeldByAnotherOwnedNamespaceProvesDeath(t *testing.T) {
	m, fake, id := retirementFixture(t)
	first := create(t, m)
	nsid := m.ids[first].NSID

	delete(fake.present, first)

	second := create(t, m)
	if m.ids[second].NSID != nsid {
		t.Fatal("the fake did not reuse the nsid")
	}

	requireSettled(t, m, first, m.Delete(context.Background(), first))

	if id.lookups == 0 {
		t.Fatal("no nsid lookup")
	}
}

// A retiring name, or one with a marker left, is never created again; a creation whose identity cannot
// be recorded stays owned and is never deleted.
func TestCreationRefusals(t *testing.T) {
	m, fake, id := retirementFixture(t)
	name := create(t, m)

	id.pin(name, true)
	requireRetiring(t, m, name, m.Delete(context.Background(), name))

	if err := m.createLocked(context.Background(), name); !errors.Is(err, ErrNetNSStateUncertain) {
		t.Fatalf("retiring name created again: %v", err)
	}

	const marked = "egresslab-lab-00000000000000ee"
	if err := m.markers.write(marked, nil); err != nil {
		t.Fatal(err)
	}

	adds := fake.count("add")
	if err := m.createLocked(context.Background(), marked); err == nil || fake.count("add") != adds {
		t.Fatalf("created over a marker: %v", err)
	}

	for _, fail := range []func(){func() { id.foreign = true }, func() { id.markErr = errors.New("nsid refused") }} {
		fail()

		quarantined, err := m.Create(context.Background())
		if !errors.Is(err, ErrNetNSStateUncertain) || quarantined != "" {
			t.Fatalf("creation without identity: %q %v", quarantined, err)
		}
	}

	for n := range m.owned {
		if _, known := m.ids[n]; !known {
			if err := m.Delete(context.Background(), n); !errors.Is(err, ErrNetNSStateUncertain) || !fake.present[n] {
				t.Fatalf("namespace without identity deleted: %v", err)
			}
		}
	}
}
