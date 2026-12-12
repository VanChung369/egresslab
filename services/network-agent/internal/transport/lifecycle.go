package transport

import (
	"context"
	"errors"
	"time"
)

var (
	ErrTransportPrepare               = errors.New("transport prepare failed")
	ErrTransportStart                 = errors.New("transport start failed")
	ErrTransportVerify                = errors.New("transport verification failed")
	ErrTransportRetirementUnconfirmed = errors.New("transport retirement unconfirmed")

	// ErrSlotOccupied is a Prepare refusal that changed nothing: retiring would end what holds the slot.
	ErrSlotOccupied = errors.New("transport slot occupied")
)

const cleanupTimeout = 40 * time.Second

func PrepareAndStart(ctx context.Context, instance ManagedInstance, owner Owner) error {
	if instance == nil {
		return ErrInvalidOwner
	}
	if err := instance.Binding().RequireOwner(owner); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	fail := func(reason error) error {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()

		if err := Retire(cleanupCtx, instance, owner); err != nil {
			return errors.Join(reason, ErrTransportRetirementUnconfirmed)
		}
		return reason
	}

	if err := instance.Prepare(ctx); err != nil {
		if errors.Is(err, ErrSlotOccupied) {
			return errors.Join(ErrTransportPrepare, ErrSlotOccupied, ErrTransportRetirementUnconfirmed)
		}
		return fail(ErrTransportPrepare)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}

	if err := instance.Start(ctx); err != nil {
		return fail(ErrTransportStart)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}

	if err := instance.Verify(ctx); err != nil {
		return fail(ErrTransportVerify)
	}

	observation, err := instance.Inspect(ctx)
	if err != nil || observation.Owner != owner || observation.State != ResourcesPresent {
		return fail(ErrTransportVerify)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}

	return nil
}

func Retire(ctx context.Context, instance ManagedInstance, owner Owner) error {
	if instance == nil {
		return ErrInvalidOwner
	}
	if err := instance.Binding().RequireOwner(owner); err != nil {
		return err
	}

	if err := instance.Stop(ctx); err != nil {
		return ErrTransportRetirementUnconfirmed
	}

	observation, err := instance.Inspect(ctx)
	if err != nil || ctx.Err() != nil || observation.Owner != owner || observation.State != ResourcesAbsent {
		return ErrTransportRetirementUnconfirmed
	}

	return nil
}
