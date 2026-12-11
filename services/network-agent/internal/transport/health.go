package transport

import (
	"context"
	"errors"
)

var (
	ErrTransportUnhealthy        = errors.New("transport health check failed")
	ErrTransportUnavailable      = errors.New("transport resources absent")
	ErrTransportInventoryUnknown = errors.New("transport resource inventory unavailable")
)

func CheckManagedHealth(ctx context.Context, instance ManagedInstance, expected Binding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !expected.owner.Valid() || expected.config.Kind != KindRelay {
		return ErrInvalidConfig
	}
	if err := expected.config.validate(); err != nil {
		return err
	}
	if instance == nil {
		return ErrTransportUnavailable
	}
	if instance.Binding() != expected {
		return ErrOwnershipMismatch
	}

	if err := instance.Health(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrTransportUnhealthy
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	observation, err := instance.Inspect(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return ErrTransportInventoryUnknown
	}
	if observation.Owner != expected.Owner() || instance.Binding() != expected {
		return ErrOwnershipMismatch
	}

	switch observation.State {
	case ResourcesPresent:
		return nil
	case ResourcesAbsent:
		return ErrTransportUnavailable
	default:
		return ErrTransportInventoryUnknown
	}
}
