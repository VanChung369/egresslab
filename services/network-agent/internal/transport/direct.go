package transport

type directAdapter struct{}

var _ Adapter = directAdapter{}

func (directAdapter) Descriptor() Descriptor {
	return Descriptor{
		ID:   AdapterDirect,
		Kind: KindDirect,

		SingleHop: true,
		EntryHop:  true,
		ExitHop:   true,

		ManagedResources: false,
	}
}

func (d directAdapter) Validate(cfg Config, role HopRole) error {
	if !cfg.IsDirect() {
		return ErrInvalidConfig
	}
	if !d.Descriptor().Supports(role) {
		return ErrUnsupportedRole
	}
	return nil
}
