package transport

import "context"

type Descriptor struct {
	ID   AdapterID
	Kind Kind

	SingleHop bool
	EntryHop  bool
	ExitHop   bool

	ManagedResources bool
}

func (d Descriptor) Supports(role HopRole) bool {
	switch role {
	case RoleSingle:
		return d.SingleHop
	case RoleEntry:
		return d.EntryHop
	case RoleExit:
		return d.ExitHop
	default:
		return false
	}
}

type Adapter interface {
	Descriptor() Descriptor
	Validate(Config, HopRole) error
}

type ResourceState uint8

const (
	ResourcesUnknown ResourceState = iota
	ResourcesPresent
	ResourcesAbsent
)

type Observation struct {
	Owner Owner
	State ResourceState
}

type ManagedInstance interface {
	Binding() Binding

	Prepare(context.Context) error
	Start(context.Context) error
	Verify(context.Context) error
	Health(context.Context) error
	Stop(context.Context) error

	Inspect(context.Context) (Observation, error)
}
