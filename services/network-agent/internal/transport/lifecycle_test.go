package transport

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const lifecycleSecret = "secret-from-child-output"

type lifecycleFake struct {
	binding Binding

	prepareErr error
	startErr   error
	verifyErr  error
	stopErr    error
	inspectErr error

	verifyObservation *Observation
	verifyInspectErr  error
	onStart           func()
	onHealth          func()
	onInspect         func()
	healthErr         error

	state ResourceState

	prepareCalls int
	startCalls   int
	verifyCalls  int
	stopCalls    int
	healthCalls  int
	inspectCalls int

	keepResources bool
}

func (f *lifecycleFake) Binding() Binding {
	return f.binding
}

func (f *lifecycleFake) Prepare(context.Context) error {
	f.prepareCalls++
	if errors.Is(f.prepareErr, ErrSlotOccupied) {
		return f.prepareErr
	}
	f.state = ResourcesPresent
	return f.prepareErr
}

func (f *lifecycleFake) Start(context.Context) error {
	f.startCalls++
	if f.onStart != nil {
		f.onStart()
	}
	return f.startErr
}

func (f *lifecycleFake) Verify(context.Context) error {
	f.verifyCalls++
	return f.verifyErr
}

func (f *lifecycleFake) Health(context.Context) error {
	f.healthCalls++
	if f.onHealth != nil {
		f.onHealth()
	}
	return f.healthErr
}

func (f *lifecycleFake) Stop(context.Context) error {
	f.stopCalls++
	if f.stopErr != nil {
		return f.stopErr
	}
	if !f.keepResources {
		f.state = ResourcesAbsent
	}
	return nil
}

func (f *lifecycleFake) Inspect(context.Context) (Observation, error) {
	f.inspectCalls++
	if f.onInspect != nil {
		f.onInspect()
	}
	if f.inspectCalls == 1 && f.stopCalls == 0 {
		if f.verifyInspectErr != nil {
			return Observation{}, f.verifyInspectErr
		}
		if f.verifyObservation != nil {
			return *f.verifyObservation, nil
		}
	}
	return Observation{Owner: f.binding.Owner(), State: f.state}, f.inspectErr
}

func newLifecycleFake(t *testing.T) *lifecycleFake {
	t.Helper()

	binding, err := NewRegistry().Bind(DirectConfig(), testOwner())
	if err != nil {
		t.Fatal(err)
	}

	return &lifecycleFake{binding: binding, state: ResourcesAbsent}
}

func requireConfirmedCleanup(t *testing.T, fake *lifecycleFake) {
	t.Helper()

	if fake.stopCalls != 1 || fake.state != ResourcesAbsent {
		t.Fatalf("cleanup was not confirmed: %d stops, state %d", fake.stopCalls, fake.state)
	}
}

func TestLifecycleStartsAndRetires(t *testing.T) {
	fake := newLifecycleFake(t)
	owner := fake.Binding().Owner()

	if err := PrepareAndStart(context.Background(), fake, owner); err != nil {
		t.Fatal(err)
	}
	if fake.prepareCalls != 1 || fake.startCalls != 1 || fake.verifyCalls != 1 || fake.stopCalls != 0 ||
		fake.state != ResourcesPresent {
		t.Fatalf("unexpected lifecycle: %+v", fake)
	}

	if err := Retire(context.Background(), fake, owner); err != nil {
		t.Fatal(err)
	}
	requireConfirmedCleanup(t, fake)
}

// An occupied slot is refused without retiring: the stop would end what holds it.
func TestLifecycleOccupiedSlotUntouched(t *testing.T) {
	fake := newLifecycleFake(t)
	fake.prepareErr = ErrSlotOccupied
	err := PrepareAndStart(context.Background(), fake, fake.Binding().Owner())
	if !errors.Is(err, ErrTransportPrepare) || !errors.Is(err, ErrSlotOccupied) ||
		!errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("got %v", err)
	}
	if fake.stopCalls != 0 || fake.startCalls != 0 {
		t.Fatalf("stop %d, start %d", fake.stopCalls, fake.startCalls)
	}
}

func TestLifecycleRollback(t *testing.T) {
	failure := errors.New(lifecycleSecret)

	tests := []struct {
		name   string
		mutate func(*lifecycleFake)
		want   error
	}{
		{"prepare", func(f *lifecycleFake) { f.prepareErr = failure }, ErrTransportPrepare},
		{"start", func(f *lifecycleFake) { f.startErr = failure }, ErrTransportStart},
		{"verify", func(f *lifecycleFake) { f.verifyErr = failure }, ErrTransportVerify},
		{"inspect error", func(f *lifecycleFake) { f.verifyInspectErr = failure }, ErrTransportVerify},
		{"inspect absent", func(f *lifecycleFake) {
			f.verifyObservation = &Observation{Owner: f.binding.Owner(), State: ResourcesAbsent}
		}, ErrTransportVerify},
		{"inspect unknown", func(f *lifecycleFake) {
			f.verifyObservation = &Observation{Owner: f.binding.Owner(), State: ResourcesUnknown}
		}, ErrTransportVerify},
		{"inspect other owner", func(f *lifecycleFake) {
			other := f.binding.Owner()
			other.Role = RoleEntry
			f.verifyObservation = &Observation{Owner: other, State: ResourcesPresent}
		}, ErrTransportVerify},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newLifecycleFake(t)
			tt.mutate(fake)

			err := PrepareAndStart(context.Background(), fake, fake.Binding().Owner())
			if !errors.Is(err, tt.want) {
				t.Fatalf("want %v, got %v", tt.want, err)
			}
			if errors.Is(err, ErrTransportRetirementUnconfirmed) {
				t.Fatalf("cleanup reported unconfirmed: %v", err)
			}
			if strings.Contains(err.Error(), lifecycleSecret) {
				t.Fatalf("cause reflected: %v", err)
			}
			requireConfirmedCleanup(t, fake)
		})
	}
}

func TestLifecycleUnconfirmedCleanup(t *testing.T) {
	for name, mutate := range map[string]func(*lifecycleFake){
		"resources kept": func(f *lifecycleFake) { f.keepResources = true },
		"stop failed":    func(f *lifecycleFake) { f.stopErr = errors.New(lifecycleSecret) },
		"inspect failed": func(f *lifecycleFake) { f.inspectErr = errors.New(lifecycleSecret) },
	} {
		t.Run(name, func(t *testing.T) {
			fake := newLifecycleFake(t)
			fake.startErr = errors.New("start failed")
			mutate(fake)

			err := PrepareAndStart(context.Background(), fake, fake.Binding().Owner())
			if !errors.Is(err, ErrTransportRetirementUnconfirmed) || !errors.Is(err, ErrTransportStart) {
				t.Fatalf("unconfirmed cleanup accepted: %v", err)
			}
			if strings.Contains(err.Error(), lifecycleSecret) {
				t.Fatalf("cause reflected: %v", err)
			}
		})
	}
}

func TestLifecycleWrongOwner(t *testing.T) {
	for name, mutate := range map[string]func(*Owner){
		"role":       func(o *Owner) { o.Role = RoleExit },
		"profile":    func(o *Owner) { o.ProfileID = testProfilePrefix + strings.Repeat("d", 16) },
		"lab":        func(o *Owner) { o.LabNamespace = testLabPrefix + strings.Repeat("e", 16) },
		"generation": func(o *Owner) { o.Generation = testGenerationPrefix + strings.Repeat("f", 32) },
		"invalid":    func(o *Owner) { o.Generation = "" },
		"zero":       func(o *Owner) { *o = Owner{} },
	} {
		t.Run(name, func(t *testing.T) {
			fake := newLifecycleFake(t)
			owner := fake.Binding().Owner()
			mutate(&owner)

			if err := PrepareAndStart(context.Background(), fake, owner); !errors.Is(err, ErrOwnershipMismatch) {
				t.Fatalf("wrong owner accepted: %v", err)
			}
			if err := Retire(context.Background(), fake, owner); !errors.Is(err, ErrOwnershipMismatch) {
				t.Fatalf("wrong owner retired: %v", err)
			}
			if fake.prepareCalls != 0 || fake.startCalls != 0 || fake.stopCalls != 0 || fake.inspectCalls != 0 {
				t.Fatal("wrong owner triggered mutation")
			}
		})
	}
}

func TestLifecycleCanceledContext(t *testing.T) {
	fake := newLifecycleFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := PrepareAndStart(ctx, fake, fake.Binding().Owner()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context accepted: %v", err)
	}
	if fake.prepareCalls != 0 || fake.stopCalls != 0 {
		t.Fatal("canceled context triggered mutation")
	}
}

func TestLifecycleCanceledDuringStart(t *testing.T) {
	fake := newLifecycleFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake.onStart = cancel

	err := PrepareAndStart(ctx, fake, fake.Binding().Owner())
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("want a confirmed rollback after cancel, got %v", err)
	}
	if fake.verifyCalls != 0 {
		t.Fatal("verified after cancel")
	}
	requireConfirmedCleanup(t, fake)
}

func TestRetireRequiresAbsence(t *testing.T) {
	for name, mutate := range map[string]func(*lifecycleFake){
		"stop failed":    func(f *lifecycleFake) { f.stopErr = errors.New(lifecycleSecret) },
		"inspect failed": func(f *lifecycleFake) { f.inspectErr = errors.New(lifecycleSecret) },
		"resources kept": func(f *lifecycleFake) { f.keepResources = true },
		"state unknown": func(f *lifecycleFake) {
			f.keepResources = true
			f.state = ResourcesUnknown
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newLifecycleFake(t)
			fake.state = ResourcesPresent
			mutate(fake)

			err := Retire(context.Background(), fake, fake.Binding().Owner())
			if !errors.Is(err, ErrTransportRetirementUnconfirmed) {
				t.Fatalf("retirement confirmed: %v", err)
			}
			if strings.Contains(err.Error(), lifecycleSecret) {
				t.Fatalf("cause reflected: %v", err)
			}
		})
	}

	fake := newLifecycleFake(t)
	fake.state = ResourcesPresent
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Retire(ctx, fake, fake.Binding().Owner()); !errors.Is(err, ErrTransportRetirementUnconfirmed) {
		t.Fatalf("retirement confirmed under a canceled context: %v", err)
	}
}

func TestLifecycleNilInstance(t *testing.T) {
	if err := PrepareAndStart(context.Background(), nil, testOwner()); !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("nil instance started: %v", err)
	}
	if err := Retire(context.Background(), nil, testOwner()); !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("nil instance retired: %v", err)
	}
}
