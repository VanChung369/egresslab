package transport

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type nilWrapper struct{}

func (nilWrapper) Error() string { return "wrapper of nothing" }
func (nilWrapper) Unwrap() error { return nil }

// claims reports itself as claim through Is, as net's timeouts do, and wraps wrapped.
type claims struct{ claim, wrapped error }

func (c claims) Error() string        { return "claims" }
func (c claims) Is(target error) bool { return target == c.claim }
func (c claims) Unwrap() error        { return c.wrapped }

func TestClassifyFailure(t *testing.T) {
	for _, tc := range []struct {
		err    error
		class  FailureClass
		action FailureAction
	}{
		{ErrTransportPrepare, FailureStartup, ActionRollback},
		{ErrTransportStart, FailureStartup, ActionRollback},
		{ErrTransportVerify, FailureVerification, ActionRollback},
		{ErrTransportUnavailable, FailureUnavailable, ActionFault},
		{ErrTransportUnhealthy, FailureUnhealthy, ActionFault},
		{ErrTransportInventoryUnknown, FailureUnknown, ActionQuarantine},
		{ErrOwnershipMismatch, FailureOwnership, ActionQuarantine},
		{ErrSlotOccupied, FailureResourceConflict, ActionRefuse},
		{ErrTransportRetirementUnconfirmed, FailureRetirement, ActionKeepReservation},
		{ErrUnsupportedAdapter, FailureConfiguration, ActionRefuse},
		{ErrUnsupportedRole, FailureConfiguration, ActionRefuse},
		{ErrInvalidConfig, FailureConfiguration, ActionRefuse},
		{ErrInvalidRoutePlan, FailureConfiguration, ActionRefuse},
		{claims{context.DeadlineExceeded, nil}, FailureDeadline, ActionNone},
		{context.Canceled, FailureCancellation, ActionNone},
		{context.DeadlineExceeded, FailureDeadline, ActionNone},
		{ErrInvalidOwner, FailureUnknown, ActionQuarantine},
		{errors.New("not a transport error"), FailureUnknown, ActionQuarantine},
	} {
		for form, err := range map[string]error{
			"bare":    tc.err,
			"wrapped": fmt.Errorf("hop: %w", tc.err),
			"joined":  errors.Join(context.Canceled, fmt.Errorf("hop: %w", tc.err)),
		} {
			if class := ClassifyFailure(err); class != tc.class || class.Action() != tc.action {
				t.Errorf("%v %s: class %d, action %d", tc.err, form, class, class.Action())
			}
		}
	}
	if class := ClassifyFailure(nil); class != FailureNone || class.Action() != ActionNone {
		t.Errorf("nil: %d", class)
	}
}

// An error carrying several classes takes the most cautious one.
func TestClassifyFailurePrecedence(t *testing.T) {
	unknown := errors.New("not a transport error")
	for name, tc := range map[string]struct {
		err   error
		class FailureClass
	}{
		"cancellation with an unconfirmed retirement": {errors.Join(context.Canceled, ErrTransportRetirementUnconfirmed), FailureRetirement},
		"deadline with an unconfirmed retirement":     {fmt.Errorf("stop: %w", errors.Join(context.DeadlineExceeded, ErrTransportRetirementUnconfirmed)), FailureRetirement},
		"ownership with an unconfirmed retirement":    {errors.Join(ErrOwnershipMismatch, ErrTransportRetirementUnconfirmed), FailureRetirement},
		"occupied slot at prepare":                    {errors.Join(ErrTransportPrepare, ErrSlotOccupied), FailureResourceConflict},
		"start failure with cancellation":             {errors.Join(ErrTransportStart, context.Canceled), FailureStartup},
		"health failure with ownership":               {errors.Join(ErrTransportUnhealthy, ErrOwnershipMismatch), FailureOwnership},
		"health failure with an occupied slot":        {errors.Join(ErrSlotOccupied, ErrTransportUnhealthy), FailureUnhealthy},
		"verification with an occupied slot":          {errors.Join(ErrTransportVerify, ErrSlotOccupied), FailureResourceConflict},
		"unknown inventory with a deadline":           {errors.Join(context.DeadlineExceeded, ErrTransportInventoryUnknown), FailureUnknown},
		"unknown error with cancellation":             {errors.Join(unknown, context.Canceled), FailureUnknown},
		"unknown error with a startup failure":        {errors.Join(ErrTransportStart, unknown), FailureUnknown},
		"cancellation wrapping a retirement":          {claims{context.Canceled, ErrTransportRetirementUnconfirmed}, FailureRetirement},
		"retirement wrapping a cancellation":          {claims{ErrTransportRetirementUnconfirmed, context.Canceled}, FailureRetirement},
		"wrapper of nothing":                          {nilWrapper{}, FailureUnknown},
		"wrapper of a wrapper of nothing":             {fmt.Errorf("hop: %w", nilWrapper{}), FailureUnknown},
	} {
		if class := ClassifyFailure(tc.err); class != tc.class {
			t.Errorf("%s: class %d, want %d", name, class, tc.class)
		}
	}
}

// What the lifecycle, health and retirement return keeps its meaning once classified.
func TestClassifyLifecycleFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	canceled := newLifecycleFake(t)
	canceled.onStart, canceled.stopErr = cancel, errors.New(lifecycleSecret)
	occupied := newLifecycleFake(t)
	occupied.prepareErr = ErrSlotOccupied
	occupiedErr := PrepareAndStart(context.Background(), occupied, testOwner())
	if !errors.Is(occupiedErr, ErrSlotOccupied) || occupied.stopCalls != 0 {
		t.Fatalf("occupied slot: %v", occupiedErr)
	}

	health := func(change func(*lifecycleFake)) error {
		fake := newHealthFake(t)
		change(fake)
		return CheckManagedHealth(context.Background(), fake, fake.binding)
	}
	done, stop := context.WithCancel(context.Background())
	stop()
	expired, expire := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expire()
	canceledHealth := func(change func(*lifecycleFake, context.CancelFunc)) error {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake := newHealthFake(t)
		change(fake, cancel)
		return CheckManagedHealth(ctx, fake, fake.binding)
	}
	_, hop := hopFake(t, RoleSingle, ResourcesAbsent)
	single := RoutePlan{Topology: TopologySingleHop, Entry: relayConfig}

	for name, tc := range map[string]struct {
		err    error
		action FailureAction
	}{
		"start canceled, retirement failed": {PrepareAndStart(ctx, canceled, testOwner()), ActionKeepReservation},
		"slot occupied":                     {occupiedErr, ActionKeepReservation},
		"health failed":                     {health(func(f *lifecycleFake) { f.healthErr = errors.New(lifecycleSecret) }), ActionFault},
		"resources gone":                    {health(func(f *lifecycleFake) { f.state = ResourcesAbsent }), ActionFault},
		"inventory unreadable":              {health(func(f *lifecycleFake) { f.inspectErr = errors.New(lifecycleSecret) }), ActionQuarantine},
		"inventory unknown":                 {health(func(f *lifecycleFake) { f.state = ResourcesUnknown }), ActionQuarantine},
		"health canceled":                   {CheckManagedHealth(done, newHealthFake(t), newHealthFake(t).binding), ActionNone},
		"health expired":                    {CheckManagedHealth(expired, newHealthFake(t), newHealthFake(t).binding), ActionNone},
		"canceled during health":            {canceledHealth(func(f *lifecycleFake, c context.CancelFunc) { f.onHealth = c }), ActionNone},
		"canceled during failing health": {canceledHealth(func(f *lifecycleFake, c context.CancelFunc) {
			f.onHealth, f.healthErr = c, errors.New(lifecycleSecret)
		}), ActionNone},
		"canceled during inspect":     {canceledHealth(func(f *lifecycleFake, c context.CancelFunc) { f.onInspect = c }), ActionNone},
		"retirement before WireGuard": {RetireRoute(context.Background(), single, ResourcesPresent, map[HopRole]RouteTransport{RoleSingle: hop}), ActionKeepReservation},
		"retirement canceled":         {RetireRoute(done, single, ResourcesAbsent, map[HopRole]RouteTransport{RoleSingle: hop}), ActionKeepReservation},
	} {
		if action := ClassifyFailure(tc.err).Action(); tc.err == nil || action != tc.action {
			t.Errorf("%s: %v, action %d", name, tc.err, action)
		}
	}
}

// Every class has its handling, and one without is quarantined.
func TestFailureActions(t *testing.T) {
	want := []FailureAction{ActionNone, ActionNone, ActionNone, ActionRefuse, ActionRollback, ActionRollback,
		ActionRefuse, ActionFault, ActionFault, ActionQuarantine, ActionQuarantine, ActionKeepReservation, ActionQuarantine}
	for class := FailureNone; int(class) < len(want); class++ {
		if class.Action() != want[class] {
			t.Errorf("class %d: action %d", class, class.Action())
		}
	}
	if FailureRetirement+1 != FailureClass(len(want)-1) || FailureClass(255).Action() != ActionQuarantine {
		t.Error("a class without a handling is not quarantined")
	}
}
