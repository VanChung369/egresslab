package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// fakeIdentity models namespaces behind names: mark makes a new one at a name, nsids go lowest-free
// first so they are reused, and a pinned namespace lives on after its name goes.
type fakeIdentity struct {
	mu     sync.Mutex
	exists netNSExists
	at     map[string]netnsIdentity
	pinned map[netnsIdentity]bool
	next   uint64

	markErr, identifyErr, heldErr error
	lookups                       int
	// foreign: mark returns a token other than the one it sets, as when name changed meanwhile.
	foreign bool
}

func newFakeIdentity(exists netNSExists) *fakeIdentity {
	return &fakeIdentity{exists: exists, at: map[string]netnsIdentity{}, pinned: map[netnsIdentity]bool{}}
}

func newTestLabManager(run netNSCommand, makeName labNameGenerator, exists netNSExists) *NetNSLabManager {
	m := newNetNSLabManager(run, makeName, exists, newFakeIdentity(exists))
	m.createNamed = func(ctx context.Context, name string, _ func(netnsIdentity) error) (netnsIdentity, error) {
		if _, err := m.run(ctx, "netns", "add", name); err != nil {
			return netnsIdentity{}, err
		}
		m.owned[name] = struct{}{}
		err := recordTestIdentity(ctx, m, name)
		return m.ids[name], err
	}
	return m
}

func fakeIdentityOf(m *NetNSLabManager) *fakeIdentity {
	return m.identity.(*fakeIdentity)
}

func recordTestIdentity(ctx context.Context, m *NetNSLabManager, name string) error {
	identity := fakeIdentityOf(m)
	token, err := identity.mark(ctx, name)
	var id netnsIdentity
	if err == nil {
		id, err = identity.identify(ctx, name, true)
	}
	if err == nil && (!id.valid() || id.Token != token) {
		err = errors.New("identity is not the one marked")
	}
	if err == nil {
		m.ids[name] = id
		if m.markers != nil {
			err = m.markers.write(name, &id)
		}
	}
	if err != nil {
		return fmt.Errorf("%w: record identity of %s: %w", ErrNetNSStateUncertain, name, err)
	}
	return nil
}

func (f *fakeIdentity) mark(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.markErr != nil {
		return "", f.markErr
	}

	f.at[name] = f.mintLocked()

	if f.foreign {
		return fmt.Sprintf("egresslab-%032x", 0), nil
	}

	return f.at[name].Token, nil
}

func (f *fakeIdentity) mintLocked() netnsIdentity {
	f.next++

	return netnsIdentity{Dev: 4, Ino: 4026531000 + f.next, NSID: f.lowestFreeLocked(), Token: fmt.Sprintf("egresslab-%032x", f.next)}
}

func (f *fakeIdentity) identify(_ context.Context, name string, full bool) (netnsIdentity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.identifyErr != nil {
		return netnsIdentity{}, f.identifyErr
	}

	present, err := f.exists(name)
	if err != nil {
		return netnsIdentity{}, err
	}

	if !present {
		return netnsIdentity{}, os.ErrNotExist
	}

	id, ok := f.at[name]
	if !ok {
		id = f.mintLocked()
		id.Token = ""
		f.at[name] = id
	}

	if !full {
		id.Token = ""
	}

	return id, nil
}

func (f *fakeIdentity) nsidHeld(nsid int32) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.lookups++

	if f.heldErr != nil {
		return false, f.heldErr
	}

	return f.liveLocked()[nsid], nil
}

// liveLocked: the nsids of namespaces with a name, or pinned.
func (f *fakeIdentity) liveLocked() map[int32]bool {
	live := map[int32]bool{}

	for name, id := range f.at {
		if present, err := f.exists(name); err == nil && present {
			live[id.NSID] = true
		}
	}

	for id, pinned := range f.pinned {
		live[id.NSID] = live[id.NSID] || pinned
	}

	return live
}

func (f *fakeIdentity) lowestFreeLocked() int32 {
	live := f.liveLocked()

	var nsid int32
	for live[nsid] {
		nsid++
	}

	return nsid
}

// recorded marks name and returns the identity its creation would record.
func (f *fakeIdentity) recorded(name string) *netnsIdentity {
	_, _ = f.mark(context.Background(), name)

	f.mu.Lock()
	defer f.mu.Unlock()

	id := f.at[name]

	return &id
}

// ownForTest owns name as createLocked does once "netns add" succeeded: identity and marker recorded.
func ownForTest(t *testing.T, m *NetNSLabManager, name string) {
	t.Helper()

	m.owned[name] = struct{}{}

	if err := recordTestIdentity(context.Background(), m, name); err != nil {
		t.Fatal(err)
	}
}

// identifyByHand gives a manager built field by field a fake identity under which a name exists while
// owned, and records one for each name it owns already.
func identifyByHand(m *NetNSLabManager) *NetNSLabManager {
	m.identity = newFakeIdentity(func(name string) (bool, error) {
		_, owned := m.owned[name]
		return owned, nil
	})
	m.ids, m.retiring, m.retireWait = map[string]netnsIdentity{}, map[string]netnsIdentity{}, time.Second

	for name := range m.owned {
		if err := recordTestIdentity(context.Background(), m, name); err != nil {
			panic(err)
		}
	}

	return m
}

// pin keeps the namespace now at name alive after its name goes; unpin lets it die.
func (f *fakeIdentity) pin(name string, pinned bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.pinned[f.at[name]] = pinned
}

func (f *fakeIdentity) unpinAll() {
	f.mu.Lock()
	defer f.mu.Unlock()

	clear(f.pinned)
}

// replace puts another namespace at name. With reuse it takes the old one's inode and nsid, the old
// one being gone, so only the token tells them apart.
func (f *fakeIdentity) replace(name string, reuse bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	old := f.at[name]
	f.at[name] = f.mintLocked()

	if reuse {
		id := f.at[name]
		id.Dev, id.Ino, id.NSID = old.Dev, old.Ino, old.NSID
		f.at[name] = id
	}
}
