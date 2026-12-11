package transport

import "github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"

type Owner struct {
	ProfileID    string
	LabNamespace string
	Generation   string
	Role         HopRole
}

func (o Owner) Valid() bool {
	return helperauth.ValidProfileID(o.ProfileID) &&
		helperauth.ValidLabNamespace(o.LabNamespace) &&
		helperauth.ValidTunnelGeneration(o.Generation) &&
		o.Role.valid()
}

type Binding struct {
	owner  Owner
	config Config
}

func (b Binding) Owner() Owner {
	return b.owner
}

func (b Binding) Config() Config {
	return b.config
}

func (b Binding) RequireOwner(owner Owner) error {
	if !b.owner.Valid() || !owner.Valid() || b.owner != owner {
		return ErrOwnershipMismatch
	}
	return nil
}
