package wstunnel

import "github.com/VanChung369/egresslab/services/network-agent/internal/transport"

type Adapter struct{}

var _ transport.Adapter = Adapter{}

func (Adapter) Descriptor() transport.Descriptor {
	return transport.Descriptor{
		ID:   transport.AdapterWSTunnel,
		Kind: transport.KindRelay,

		SingleHop: true,
		EntryHop:  true,
		ExitHop:   false,

		ManagedResources: true,
	}
}

func (a Adapter) Validate(cfg transport.Config, role transport.HopRole) error {
	if cfg.Kind != transport.KindRelay || cfg.Adapter != transport.AdapterWSTunnel {
		return transport.ErrInvalidConfig
	}
	if !a.Descriptor().Supports(role) {
		return transport.ErrUnsupportedRole
	}
	return nil
}
