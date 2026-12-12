//go:build linux

package transport

import (
	"context"
	"slices"
	"sync"
	"time"
)

// pendingSettle is well past execVerifyTimeout: a child started from a pending record has executed the
// target, as the relay uid and tagged, or failed.
const pendingSettle = 5 * time.Second

// managedProcess is the ManagedInstance of one relay process. Everything but the child handle is in
// the store, so after a helper restart an adopted instance can inspect, check or stop the process its
// predecessor started. Without the handle, only an adopted instance stops anything.
type managedProcess struct {
	binding Binding
	store   processStore
	target  Executable
	command func() (childCommand, error)
	check   func(context.Context, ProcessRecord) error
	grace   time.Duration
	settle  time.Duration
	scan    slotScan
	adopted bool

	mu    sync.Mutex
	child *child
}

type processSpec struct {
	launcher, target Executable
	credentials      childCredentials
	launch           Launch
}

// newManagedProcess takes an opened store and verified executables; it never initializes the store.
func newManagedProcess(binding Binding, store processStore, spec processSpec) (*managedProcess, error) {
	if !binding.owner.Valid() || store.dir == "" || !spec.credentials.valid() {
		return nil, ErrInvalidOwner
	}
	return &managedProcess{
		binding: binding,
		store:   store,
		target:  spec.target,
		command: func() (childCommand, error) {
			return newChildCommand(spec.launcher, spec.target, spec.credentials, spec.launch.Allowed,
				spec.launch.Values, spec.launch.Args)
		},
		check: func(ctx context.Context, record ProcessRecord) error {
			return awaitProcess(ctx, record, spec.credentials.uid, spec.credentials.gid)
		},
		grace:  childStopGrace,
		settle: pendingSettle,
		scan:   slotScan{uid: spec.credentials.uid},
	}, nil
}

// adoptManagedProcess is for a helper that restarted: the instance may stop the recorded process.
func adoptManagedProcess(binding Binding, store processStore, spec processSpec) (*managedProcess, error) {
	p, err := newManagedProcess(binding, store, spec)
	if err == nil {
		p.adopted = true
	}
	return p, err
}

func (p *managedProcess) Binding() Binding {
	return p.binding
}

func (p *managedProcess) owner() Owner {
	return p.binding.owner
}

// Prepare refuses, with ErrSlotOccupied, a slot holding anything but nothing or this owner's finished
// process, whose record it clears.
func (p *managedProcess) Prepare(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.child != nil || p.inspect().State != ResourcesAbsent {
		return ErrSlotOccupied
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.store.clear(p.owner())
}

func (p *managedProcess) Start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.child != nil {
		return ErrRecordExists
	}
	command, err := p.command()
	if err != nil {
		return err
	}
	if err := tagCommand(command, p.owner()); err != nil {
		return err
	}
	c, err := p.store.start(ctx, p.owner(), command, p.target)
	if err != nil {
		return err
	}
	c.grace = p.grace
	p.child = c
	return nil
}

func (p *managedProcess) Verify(ctx context.Context) error {
	return p.Health(ctx)
}

// Health checks the recorded process, not the handle, so it holds after a helper restart.
func (p *managedProcess) Health(ctx context.Context) error {
	stored, found, err := p.store.load(p.owner())
	if err != nil || !found || stored.pending() || stored.record().Owner != p.owner() {
		return ErrChildIdentity
	}
	return p.check(ctx, stored.record())
}

// Stop ends this owner's processes, every one carrying its tag, then removes its record. Without its
// child an instance that did not adopt touches nothing. Another owner's record, or with a child any
// record not naming it, stays untouched. An unreadable record still lets the child be stopped. Either
// way the stop fails unless the slot is left empty.
func (p *managedProcess) Stop(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.child == nil && !p.adopted {
		if p.inspect().State != ResourcesAbsent {
			return ErrRecordLive
		}
		return nil
	}
	stored, found, err := p.store.load(p.owner())
	switch {
	case err == nil && found && stored.record().Owner != p.owner():
		return ErrRecordOwner
	case err == nil && found && p.child != nil && stored.record().Process != p.child.identity:
		return ErrRecordLive
	}
	if p.child != nil {
		if stopErr := p.child.stop(ctx); stopErr != nil {
			return stopErr
		}
	}
	if err != nil {
		return err
	}
	if err := p.scan.terminate(ctx, slotTag(p.owner()), p.grace); err != nil {
		return err
	}
	if found {
		err = p.release(ctx, stored)
	}
	if err == nil {
		p.child = nil
	}
	return err
}

// release removes the record once its process is gone. A pending record names no process. A child
// started from it dies with its helper while still root (Pdeathsig), and setpriv clears that signal at
// its first credential change, just before it drops to the relay uid. So once the record is older than
// settle, any such child carries the tag the scan has just found none of.
func (p *managedProcess) release(ctx context.Context, stored storedRecord) error {
	if !stored.pending() {
		if err := stopRecorded(ctx, stored.record(), p.grace); err != nil {
			return err
		}
		return p.store.clear(p.owner())
	}
	if p.store.age(p.owner()) < p.settle {
		return ErrRecordLive
	}
	return p.store.abandon(p.owner())
}

func (p *managedProcess) Inspect(ctx context.Context) (Observation, error) {
	if err := ctx.Err(); err != nil {
		return Observation{}, err
	}
	return p.inspect(), nil
}

// inspect is the record's state, made worse, never better, by the tag scan: a tagged process of this
// owner makes Absent Present, and one of another owner in the slot, or a failed scan, makes it Unknown.
func (p *managedProcess) inspect() Observation {
	observation := p.store.inspect(p.owner())
	found, err := p.scan.find(slotPrefix(p.owner()))
	defer closeSlotProcesses(found)
	foreign := slices.ContainsFunc(found, func(s slotProcess) bool { return s.tag != slotTag(p.owner()) })
	switch {
	case err != nil || foreign:
		observation.State = ResourcesUnknown
	case len(found) > 0 && observation.State == ResourcesAbsent:
		observation.State = ResourcesPresent
	}
	return observation
}
