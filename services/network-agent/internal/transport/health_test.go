package transport

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func testManagedRegistry() *Registry {
	registry := NewRegistry()
	registry.adapters[AdapterWSTunnel] = fakeAdapter{descriptor: Descriptor{
		ID: AdapterWSTunnel, Kind: KindRelay, SingleHop: true, EntryHop: true, ManagedResources: true,
	}}
	return registry
}

func newHealthFake(t *testing.T) *lifecycleFake {
	t.Helper()

	binding, err := testManagedRegistry().Bind(testRelay, testOwner())
	if err != nil {
		t.Fatal(err)
	}
	return &lifecycleFake{binding: binding, state: ResourcesPresent}
}

func otherGeneration() string {
	return testGenerationPrefix + strings.Repeat("f", 32)
}

func requireHealthOnly(t *testing.T, fake *lifecycleFake, err error) {
	t.Helper()

	if err != nil && strings.Contains(err.Error(), lifecycleSecret) {
		t.Fatal("adapter error reflected")
	}
	if fake.prepareCalls != 0 || fake.startCalls != 0 || fake.verifyCalls != 0 || fake.stopCalls != 0 {
		t.Fatal("health changed the lifecycle")
	}
}

func TestManagedHealth(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(*lifecycleFake, context.CancelFunc)
		want     error
		inspects int
	}{
		{"healthy", func(*lifecycleFake, context.CancelFunc) {}, nil, 1},
		{"unhealthy", func(f *lifecycleFake, _ context.CancelFunc) {
			f.healthErr = errors.New(lifecycleSecret)
		}, ErrTransportUnhealthy, 0},
		{"resources absent", func(f *lifecycleFake, _ context.CancelFunc) {
			f.state = ResourcesAbsent
		}, ErrTransportUnavailable, 1},
		{"resources unknown", func(f *lifecycleFake, _ context.CancelFunc) {
			f.state = ResourcesUnknown
		}, ErrTransportInventoryUnknown, 1},
		{"inventory error", func(f *lifecycleFake, _ context.CancelFunc) {
			f.inspectErr = errors.New(lifecycleSecret)
		}, ErrTransportInventoryUnknown, 1},
		{"observed generation", func(f *lifecycleFake, _ context.CancelFunc) {
			owner := f.binding.Owner()
			owner.Generation = otherGeneration()
			f.verifyObservation = &Observation{Owner: owner, State: ResourcesPresent}
		}, ErrOwnershipMismatch, 1},
		{"binding changed during inspect", func(f *lifecycleFake, _ context.CancelFunc) {
			f.onInspect = func() { f.binding.config = Config{Kind: KindRelay, Adapter: "other"} }
		}, ErrOwnershipMismatch, 1},
		{"canceled during health", func(f *lifecycleFake, cancel context.CancelFunc) {
			f.onHealth = cancel
		}, context.Canceled, 0},
		{"canceled during failing health", func(f *lifecycleFake, cancel context.CancelFunc) {
			f.onHealth = cancel
			f.healthErr = errors.New(lifecycleSecret)
		}, context.Canceled, 0},
		{"canceled during inspect", func(f *lifecycleFake, cancel context.CancelFunc) {
			f.onInspect = cancel
		}, context.Canceled, 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newHealthFake(t)
			expected := fake.Binding()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tt.mutate(fake, cancel)

			err := CheckManagedHealth(ctx, fake, expected)
			if !errors.Is(err, tt.want) {
				t.Fatalf("want %v, got %v", tt.want, err)
			}
			if fake.healthCalls != 1 || fake.inspectCalls != tt.inspects {
				t.Fatalf("health %d, inspect %d", fake.healthCalls, fake.inspectCalls)
			}
			requireHealthOnly(t, fake, err)
		})
	}
}

func TestManagedHealthRefusesExpectedBinding(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Binding)
		want   error
	}{
		{"generation", func(b *Binding) { b.owner.Generation = otherGeneration() }, ErrOwnershipMismatch},
		{"adapter", func(b *Binding) { b.config.Adapter = "other" }, ErrOwnershipMismatch},
		{"role", func(b *Binding) { b.owner.Role = RoleEntry }, ErrOwnershipMismatch},
		{"invalid owner", func(b *Binding) { b.owner.ProfileID = "" }, ErrInvalidConfig},
		{"direct config", func(b *Binding) { b.config = DirectConfig() }, ErrInvalidConfig},
		{"relay without adapter", func(b *Binding) { b.config.Adapter = "" }, ErrInvalidConfig},
		{"relay named direct", func(b *Binding) { b.config.Adapter = AdapterDirect }, ErrInvalidConfig},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newHealthFake(t)
			expected := fake.Binding()
			tt.mutate(&expected)

			err := CheckManagedHealth(context.Background(), fake, expected)
			if !errors.Is(err, tt.want) {
				t.Fatalf("want %v, got %v", tt.want, err)
			}
			if fake.healthCalls != 0 || fake.inspectCalls != 0 {
				t.Fatal("a wrong binding reached the instance")
			}
			requireHealthOnly(t, fake, err)
		})
	}
}

func TestManagedHealthWithoutInstance(t *testing.T) {
	expected := newHealthFake(t).Binding()

	if err := CheckManagedHealth(context.Background(), nil, expected); !errors.Is(err, ErrTransportUnavailable) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestManagedHealthContextDone(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()

	for name, tc := range map[string]struct {
		ctx  context.Context
		want error
	}{
		"canceled": {canceled, context.Canceled},
		"expired":  {expired, context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newHealthFake(t)

			err := CheckManagedHealth(tc.ctx, fake, fake.Binding())
			if !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
			if fake.healthCalls != 0 || fake.inspectCalls != 0 {
				t.Fatal("a finished context reached the instance")
			}
		})
	}
}
