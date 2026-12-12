package transport

import (
	"cmp"
	"slices"
)

type Registry struct {
	adapters map[AdapterID]Adapter
}

// NewRegistry resolves direct and the given adapters by their descriptor's ID; none replaces direct.
func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{adapters: map[AdapterID]Adapter{}}
	for _, adapter := range adapters {
		if adapter != nil {
			r.adapters[adapter.Descriptor().ID] = adapter
		}
	}
	r.adapters[AdapterDirect] = directAdapter{}
	return r
}

func (r *Registry) Resolve(cfg Config, role HopRole) (Adapter, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if !role.valid() {
		return nil, ErrUnsupportedRole
	}
	if r == nil {
		return nil, ErrUnsupportedAdapter
	}

	adapter, found := r.adapters[cfg.Adapter]
	if !found {
		return nil, ErrUnsupportedAdapter
	}

	descriptor := adapter.Descriptor()
	if descriptor.ID != cfg.Adapter || descriptor.Kind != cfg.Kind {
		return nil, ErrInvalidConfig
	}
	if !descriptor.Supports(role) {
		return nil, ErrUnsupportedRole
	}
	if err := adapter.Validate(cfg, role); err != nil {
		return nil, err
	}
	return adapter, nil
}

func (r *Registry) Bind(cfg Config, owner Owner) (Binding, error) {
	if !owner.Valid() {
		return Binding{}, ErrInvalidOwner
	}
	if _, err := r.Resolve(cfg, owner.Role); err != nil {
		return Binding{}, err
	}
	return Binding{owner: owner, config: cfg}, nil
}

func (r *Registry) Capabilities() []Descriptor {
	result := []Descriptor{}
	if r == nil {
		return result
	}
	for _, adapter := range r.adapters {
		result = append(result, adapter.Descriptor())
	}
	slices.SortFunc(result, func(a, b Descriptor) int {
		return cmp.Compare(a.ID, b.ID)
	})
	return result
}
