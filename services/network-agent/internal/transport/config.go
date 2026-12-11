package transport

import (
	"errors"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

type Kind string
type AdapterID string
type HopRole string

const (
	KindDirect Kind = "direct"
	KindRelay  Kind = "relay"
)

const (
	AdapterDirect   AdapterID = "direct"
	AdapterWSTunnel AdapterID = "wstunnel"
)

const (
	RoleSingle HopRole = "single"
	RoleEntry  HopRole = helperauth.StageRoleEntry
	RoleExit   HopRole = helperauth.StageRoleExit
)

var (
	ErrInvalidConfig      = errors.New("invalid transport configuration")
	ErrUnsupportedAdapter = errors.New("unsupported transport adapter")
	ErrUnsupportedRole    = errors.New("unsupported transport hop role")
	ErrInvalidOwner       = errors.New("invalid transport owner")
	ErrOwnershipMismatch  = errors.New("transport ownership mismatch")
)

type Config struct {
	Kind    Kind
	Adapter AdapterID
}

func DirectConfig() Config {
	return Config{Kind: KindDirect, Adapter: AdapterDirect}
}

func (c Config) IsDirect() bool {
	return c == DirectConfig()
}

func (c Config) validate() error {
	switch c.Kind {
	case KindDirect:
		if c.Adapter != AdapterDirect {
			return ErrInvalidConfig
		}
	case KindRelay:
		if c.Adapter == "" || c.Adapter == AdapterDirect {
			return ErrInvalidConfig
		}
	default:
		return ErrInvalidConfig
	}
	return nil
}

func (r HopRole) valid() bool {
	switch r {
	case RoleSingle, RoleEntry, RoleExit:
		return true
	default:
		return false
	}
}
